package elevenlabs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/speech"
)

// readLimit bounds one WebSocket message; audio messages are base64.
const readLimit = 16 << 20

// chunkBuffer is how many decoded chunks may wait for the consumer before
// the reader stops reading the socket (backpressure).
const chunkBuffer = 32

// SynthesizeStream opens a streaming synthesis session. It returns at once:
// the WebSocket handshake runs in the background so it overlaps the caller's
// first text, and a failure (bad key, quota, network) comes from the first
// Write, CloseSend or Chunks, as a [*speech.ProviderError].
//
// The model picks the wire API. v3 and v4 models (see [WithModel]) use the
// Text to Dialog WebSocket: audio tags like [laughs] pass through, the
// server starts speaking after about 40 characters or 8 words, and the
// alignment of each audio message is timed from that message's own start, so
// it is placed after the audio before it. Other models use the Text to Speech
// WebSocket with auto mode: tags are removed from the text and a message
// whose alignment restarts near zero (the API reference times it from the
// returned chunk) is placed after the previous one. In both, Chunk.Align times are
// measured from the start of the stream's audio, and Chunk.Audio is mono
// 16-bit PCM at the configured output rate.
//
// The voice is required ([WithVoice]). The returned stream follows the
// [speech.SynthesisStream] contract; canceling ctx ends it like Close.
func (c Client) SynthesizeStream(ctx context.Context) (speech.SynthesisStream, error) {
	cfg := c.c
	if cfg == nil {
		return nil, fmt.Errorf("elevenlabs: use New to create a Client: %w", speech.ErrInvalidOption)
	}
	if cfg.voice == "" {
		return nil, fmt.Errorf("elevenlabs: no voice (WithVoice): %w", speech.ErrInvalidOption)
	}
	sctx, cancel := context.WithCancel(ctx)
	s := &synthStream{
		cfg:    cfg,
		sctx:   sctx,
		stop:   sctx.Done(),
		cause:  sctx.Err,
		cancel: cancel,
		dlg:    isDialogue(cfg.model),
		ready:  make(chan struct{}),
		done:   make(chan struct{}),
		ch:     make(chan speech.Chunk, chunkBuffer),
		dec:    pcmDecoder{rate: cfg.rate},
	}
	go s.run(sctx)
	return s, nil
}

type synthStream struct {
	cfg    *config
	sctx   context.Context //nolint:containedctx // the session's own context: socket writes use it, never a caller's
	stop   <-chan struct{} // closed when the stream is over
	cause  func() error    // why: the context's Err
	cancel context.CancelFunc
	dlg    bool

	ready chan struct{} // closed when the handshake is over
	done  chan struct{} // closed when every goroutine has exited
	ch    chan speech.Chunk

	wmu  sync.Mutex // serializes socket writes
	conn *websocket.Conn

	mu        sync.Mutex
	closed    bool
	sentClose bool
	err       error // terminal error, set before ch is closed
	dialErr   error
	lastWrite time.Time
	strip     tagStripper

	// reader goroutine only
	dec     pcmDecoder
	samples int // samples emitted so far
	final   bool
}

func (s *synthStream) url() string {
	q := url.Values{}
	q.Set("model_id", s.cfg.model)
	q.Set("output_format", "pcm_"+strconv.Itoa(s.cfg.rate))
	q.Set("sync_alignment", "true")
	if s.dlg {
		return s.cfg.endpoint("/v1/text-to-dialogue/stream-input", q, true) //nolint:misspell // vendor endpoint name
	}
	q.Set("auto_mode", "true")
	q.Set("inactivity_timeout", "60")
	if s.cfg.lang != "" {
		q.Set("language_code", s.cfg.lang)
	}
	return s.cfg.endpoint("/v1/text-to-speech/"+url.PathEscape(s.cfg.voice)+"/stream-input", q, true)
}

// run dials, sends the first message and then reads until the end.
func (s *synthStream) run(ctx context.Context) {
	defer close(s.done)
	defer close(s.ch)
	cfg := s.cfg
	conn, resp, err := websocket.Dial( //nolint:bodyclose // a failed handshake body is closed by httpError; a successful one is handed to the websocket
		ctx, s.url(), &websocket.DialOptions{
			HTTPClient: cfg.http,
			HTTPHeader: http.Header{"xi-api-key": {cfg.key}},
		})
	if err != nil {
		s.mu.Lock()
		s.dialErr = cfg.connectErr(ctx, resp, err)
		closed := s.closed
		s.mu.Unlock()
		close(s.ready)
		if !closed {
			s.fail(s.dialErr)
		}
		return
	}
	conn.SetReadLimit(readLimit)
	s.mu.Lock()
	s.conn = conn
	closed := s.closed
	s.lastWrite = cfg.clk.Now()
	s.mu.Unlock()
	if closed {
		_ = conn.CloseNow()
		close(s.ready)
		return
	}
	cfg.debug("synthesis connected", "model", cfg.model, "dialog", s.dlg)
	var first any
	if s.dlg {
		first = map[string]any{"voices": []string{cfg.voice}}
	} else {
		m := map[string]any{"text": " "}
		if cfg.settings != nil {
			m["voice_settings"] = cfg.settings
		}
		first = m
	}
	if err := s.send(ctx, first, false); err != nil {
		s.mu.Lock()
		s.dialErr = err
		s.mu.Unlock()
		close(s.ready)
		s.fail(err)
		_ = conn.CloseNow()
		return
	}
	close(s.ready)
	var wg sync.WaitGroup
	if cfg.keepAlive > 0 {
		wg.Go(func() { s.keepAlive(ctx) })
	}
	s.read(ctx, conn)
	s.cancel()
	_ = conn.CloseNow()
	wg.Wait()
}

// fail records the terminal error (the first wins).
func (s *synthStream) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
}

func (s *synthStream) read(ctx context.Context, conn *websocket.Conn) {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			s.readEnded(ctx, err)
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var m wireMsg
		if err := json.Unmarshal(data, &m); err != nil {
			s.cfg.debug("ignoring undecodable message", "bytes", len(data))
			continue
		}
		if code, msg, ok := m.failure(); ok {
			s.fail(s.cfg.providerErr(0, code, msg))
			return
		}
		var c speech.Chunk
		if a := m.audio(); a != "" {
			pcm, err := s.dec.decode(a)
			if err != nil {
				s.fail(err)
				return
			}
			c.Audio = pcm
		}
		if s.dlg {
			// Each message is timed from its own start.
			off := time.Duration(int64(s.samples) * int64(time.Second) / int64(s.cfg.rate))
			c.Align = m.alignment().chars(off)
		} else {
			c.Align = s.placeSpeech(m.alignment(), time.Duration(int64(s.samples)*int64(time.Second)/int64(s.cfg.rate)))
		}
		s.samples += len(c.Audio.Samples)
		if m.final() {
			s.final = true
		}
		if len(c.Audio.Samples) == 0 && len(c.Align) == 0 {
			continue
		}
		select {
		case s.ch <- c:
		case <-ctx.Done():
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if !closed {
				s.fail(fmt.Errorf("elevenlabs: %w", ctx.Err()))
			}
			return
		}
	}
}

// alignSlack is how far before the audio emitted so far a message may start
// and still count as timed from the start of the take.
const alignSlack = 20 * time.Millisecond

// placeSpeech puts the alignment of a Text to Speech message on the stream's
// clock. The API reference says the times are relative to the returned
// chunk, while some servers time them from the start of the stream: a
// message that starts before the audio already emitted (off) is chunk
// relative and is moved by off, as the v3/v4 path does; any other is used as
// it is. A chunk-relative message whose leading silence reaches past off
// cannot be told apart from a take-relative one.
func (s *synthStream) placeSpeech(a *wireAlignment, off time.Duration) []speech.Char {
	chars := a.chars(0)
	if len(chars) == 0 {
		return nil
	}
	if chars[0].Start+alignSlack >= off {
		off = 0
	}
	for i := range chars {
		chars[i].Start += off
		chars[i].End += off
	}
	return chars
}

// readEnded decides whether a failed read is the normal end of the stream.
func (s *synthStream) readEnded(ctx context.Context, err error) {
	s.mu.Lock()
	closed, sent := s.closed, s.sentClose
	s.mu.Unlock()
	if closed {
		return
	}
	if ctx.Err() != nil {
		s.fail(fmt.Errorf("elevenlabs: %w", ctx.Err()))
		return
	}
	if websocket.CloseStatus(err) == websocket.StatusNormalClosure || errors.Is(err, context.Canceled) {
		if sent || s.final {
			return
		}
		pe := s.cfg.providerErr(0, "closed", "connection closed before the text ended")
		pe.Err = speech.ErrUnavailable
		s.fail(pe)
		return
	}
	if sent && s.final {
		return
	}
	s.fail(s.cfg.closeErr(err))
}

// keepAlive sends a keep-alive whenever the stream has been idle for the
// configured time, until the text is closed.
func (s *synthStream) keepAlive(ctx context.Context) {
	iv := s.cfg.keepAlive
	var msg any = map[string]any{"keep_alive": true}
	if !s.dlg {
		msg = map[string]any{"text": " "}
	}
	for {
		// Wake when the stream would have been idle for iv since the last
		// write (a write moves the deadline), so the gap never exceeds iv.
		s.mu.Lock()
		wait := iv - s.cfg.clk.Now().Sub(s.lastWrite)
		stop := s.closed || s.sentClose
		s.mu.Unlock()
		if stop {
			return
		}
		if wait <= 0 {
			if err := s.send(ctx, msg, true); err != nil {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.cfg.clk.After(wait):
		}
	}
}

// send writes one JSON message. A canceled ctx is reported before anything
// is sent. The socket write itself runs on the session's context: the
// websocket library closes the whole connection when the context of a write
// ends, which would turn one canceled call into a dead session. A keepAlive
// message is dropped once the closing message has begun, so none follows it.
func (s *synthStream) send(ctx context.Context, v any, keepAlive bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("elevenlabs: encode message: %w", err)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	conn, closed, terr, closing := s.conn, s.closed, s.err, s.sentClose
	s.mu.Unlock()
	switch {
	case keepAlive && (closed || closing):
		return speech.ErrClosed
	case conn == nil || closed:
		return speech.ErrClosed
	case terr != nil:
		return terr
	case ctx.Err() != nil:
		return fmt.Errorf("elevenlabs: write: %w", ctx.Err())
	}
	if err := conn.Write(s.sctx, websocket.MessageText, b); err != nil { //nolint:contextcheck // deliberately not the caller's ctx
		s.mu.Lock()
		closed, terr = s.closed, s.err
		s.mu.Unlock()
		switch {
		case closed:
			return speech.ErrClosed
		case terr != nil:
			return terr
		}
		return s.cfg.closeErr(err)
	}
	s.mu.Lock()
	s.lastWrite = s.cfg.clk.Now()
	s.mu.Unlock()
	return nil
}

// wait blocks until the handshake is over and returns the stream's state as
// an error when it cannot be written to.
func (s *synthStream) wait(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("elevenlabs: %w", err) // a canceled call sends nothing and consumes nothing
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return speech.ErrClosed
	}
	select {
	case <-s.ready:
	case <-ctx.Done():
		return fmt.Errorf("elevenlabs: %w", ctx.Err())
	case <-s.stop:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed || s.sentClose:
		return speech.ErrClosed
	case s.dialErr != nil:
		return s.dialErr
	case s.err != nil:
		return s.err
	case s.cause() != nil:
		return fmt.Errorf("elevenlabs: %w", s.cause())
	}
	return nil
}

// Write sends the next piece of text; it blocks until the socket accepts
// it. Tags are removed first for models of the Text to Speech API.
func (s *synthStream) Write(ctx context.Context, text string) error {
	if err := s.wait(ctx); err != nil {
		return err
	}
	if !s.dlg {
		s.mu.Lock()
		text = s.strip.push(text)
		s.mu.Unlock()
	}
	return s.sendText(ctx, text)
}

func (s *synthStream) sendText(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	chars := utf8.RuneCountInString(text) // before the separator below
	var msg any
	if s.dlg {
		msg = map[string]any{"inputs": []map[string]string{{"text": text, "voice_id": s.cfg.voice}}}
	} else {
		if text[len(text)-1] != ' ' {
			text += " "
		}
		msg = map[string]any{"text": text}
	}
	if err := s.send(ctx, msg, false); err != nil {
		return err
	}
	s.cfg.report(speech.ServiceTTS, s.cfg.model, "characters", float64(chars))
	return nil
}

// CloseSend flushes the text and asks the server to finish; Chunks ends
// after the remaining audio.
func (s *synthStream) CloseSend(ctx context.Context) error {
	s.mu.Lock()
	already := s.sentClose && !s.closed
	s.mu.Unlock()
	if already {
		return nil
	}
	if err := s.wait(ctx); err != nil {
		return err
	}
	if !s.dlg {
		s.mu.Lock()
		tail := s.strip.flush()
		s.mu.Unlock()
		if err := s.sendText(ctx, tail); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.sentClose = true
	s.mu.Unlock()
	var msg any = map[string]any{"text": ""}
	if s.dlg {
		msg = map[string]any{"close_socket": true}
	}
	return s.send(ctx, msg, false)
}

// Chunks yields the audio in order. It yields one error and ends when the
// session fails.
func (s *synthStream) Chunks(ctx context.Context) iter.Seq2[speech.Chunk, error] {
	return func(yield func(speech.Chunk, error) bool) {
		for {
			select {
			case c, ok := <-s.ch:
				if !ok {
					s.mu.Lock()
					err := s.err
					s.mu.Unlock()
					if err != nil {
						yield(speech.Chunk{}, err)
					}
					return
				}
				if !yield(c, nil) {
					return
				}
			case <-ctx.Done():
				yield(speech.Chunk{}, fmt.Errorf("elevenlabs: %w", ctx.Err()))
				return
			}
		}
	}
}

// Close ends the session; it is idempotent.
func (s *synthStream) Close() error {
	s.mu.Lock()
	s.closed = true
	conn := s.conn
	s.mu.Unlock()
	s.cancel()
	if conn != nil {
		_ = conn.CloseNow()
	}
	<-s.done
	return nil
}
