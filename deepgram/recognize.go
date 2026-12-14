package deepgram

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// Recognize opens a live recognition session on the Deepgram WebSocket
// (/v1/listen; [DefaultModel] unless [WithModel] says otherwise) and returns
// once it is connected. Handshake failures are returned here as
// [*speech.ProviderError]s ([speech.ErrUnauthorized] for a bad key and so
// on), which lets [speech.Resilient] switch to a fallback.
//
// Write accepts audio of any rate; it is converted to [WithSampleRate]
// (16 kHz by default), mono linear16, and sent in 100 ms binary frames. A
// KeepAlive message goes out whenever the stream has been idle for
// [WithKeepAlive], so a pause in the audio does not close the socket.
//
// Events maps the server's messages as follows. An interim result becomes a
// [speech.Partial] whose text is the whole utterance so far (the segments
// the server has already finalized plus the interim one). A finalized
// segment (is_final) is held back; the utterance is delivered as one
// [speech.Final], with the words of all its segments, when the server marks
// speech_final (endpointing), sends UtteranceEnd, answers a flush or ends
// the session. SpeechStarted becomes [speech.SpeechStarted]. Transcripts
// without text are dropped.
//
// CloseSend sends the rest of the audio and then the Finalize and
// CloseStream messages. The server answers with the remaining transcripts, a
// final Metadata message and a normal close: Events ends at that point, so
// the end is clean and the transcripts the server produces are delivered.
// If the server goes quiet for [WithFlushTimeout] after CloseSend (any
// message restarts that timer), the segments it had already finalized are
// delivered as a [speech.Final] and Events then yields a
// [*speech.ProviderError] wrapping [speech.ErrUnavailable]. Whole recordings
// belong in Transcribe, not in a stream written faster than real time. When the server ends a session by
// itself (a normal close without CloseSend, or the 10 second idle timeout),
// Events yields a [*speech.ProviderError] wrapping [speech.ErrSessionEnded],
// which [speech.Resilient] handles by reconnecting; it is not a failure of
// the provider. Canceling the ctx of Recognize ends the stream and Events yields the
// context error. Canceling the ctx of a single Write or CloseSend fails that
// call with the context's error and leaves the session alive; the call may
// block until the socket accepts the data, and Close unblocks it.
func (c Client) Recognize(ctx context.Context) (speech.RecognitionStream, error) {
	cfg := c.c
	if cfg == nil {
		return nil, fmt.Errorf("deepgram: use New to create a Client: %w", speech.ErrInvalidOption)
	}
	q := cfg.query()
	q.Set("encoding", "linear16")
	q.Set("sample_rate", strconv.Itoa(cfg.rate))
	q.Set("channels", "1")
	q.Set("interim_results", "true")
	q.Set("vad_events", "true")
	if cfg.endpoint > 0 {
		q.Set("endpointing", strconv.FormatInt(cfg.endpoint.Milliseconds(), 10))
	} else {
		q.Set("endpointing", "false")
	}
	if cfg.uttEnd > 0 {
		q.Set("utterance_end_ms", strconv.FormatInt(cfg.uttEnd.Milliseconds(), 10))
	}
	sctx, cancel := context.WithCancel(ctx)
	conn, resp, err := websocket.Dial( //nolint:bodyclose // a failed handshake body is closed by httpError; a successful one is handed to the websocket
		sctx, cfg.endpointURL("/v1/listen", q, true), &websocket.DialOptions{
			HTTPClient: cfg.http,
			HTTPHeader: http.Header{"Authorization": {"Token " + cfg.key}},
		})
	if err != nil {
		err = cfg.connectErr(sctx, resp, err)
		cancel()
		return nil, err
	}
	conn.SetReadLimit(readLimit)
	cfg.debug("recognition connected", "model", cfg.model, "rate", cfg.rate)
	s := &recStream{
		cfg:       cfg,
		sctx:      sctx,
		stop:      sctx.Done(),
		cancel:    cancel,
		conn:      conn,
		chunker:   audio.NewChunker(cfg.rate, audio.DefaultChunkFrame),
		q:         newEventQueue(),
		done:      make(chan struct{}),
		lastWrite: cfg.clk.Now(),
	}
	go s.run(sctx)
	return s, nil
}

type recStream struct {
	cfg    *config
	sctx   context.Context //nolint:containedctx // the session's own context: socket writes use it, never a caller's
	stop   <-chan struct{} // closed when the stream is over
	cancel context.CancelFunc
	conn   *websocket.Conn
	q      *eventQueue
	done   chan struct{}

	wmu     sync.Mutex // serializes socket writes
	chunker *audio.Chunker
	sent    bool // whether any audio was sent (producer goroutine only)

	mu        sync.Mutex
	closed    bool
	sendClose bool
	err       error // terminal error
	lastWrite time.Time
	lastRecv  time.Time // the last server message, or CloseSend, whichever is later
	timedOut  bool      // the flush timeout fired

	// The utterance being assembled; used by the reader goroutine only.
	segs  []string
	words []speech.Word
	lang  string
}

// state returns the error Write and CloseSend must return, if any.
func (s *recStream) state() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed || s.sendClose:
		return speech.ErrClosed
	case s.err != nil:
		return s.err
	}
	return nil
}

// write sends one frame; text frames carry the JSON control messages. A
// canceled ctx is reported before anything is sent. The socket write itself
// runs on the session's context: the websocket library closes the whole
// connection when the context of a write ends, which would turn one
// canceled call into a dead session. keepAlive writes are dropped once
// CloseSend has begun, so no KeepAlive follows CloseStream.
func (s *recStream) write(ctx context.Context, typ websocket.MessageType, data []byte, keepAlive bool) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	closed, terr, closing := s.closed, s.err, s.sendClose
	s.mu.Unlock()
	switch {
	case keepAlive && (closed || closing):
		return nil
	case closed:
		return speech.ErrClosed
	case terr != nil:
		return terr
	case ctx.Err() != nil:
		return fmt.Errorf("deepgram: write: %w", ctx.Err())
	}
	if err := s.conn.Write(s.sctx, typ, data); err != nil { //nolint:contextcheck // deliberately not the caller's ctx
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

func (s *recStream) sendAudio(ctx context.Context, samples []int16) error {
	err := s.write(ctx, websocket.MessageBinary, audio.PCM{Rate: s.cfg.rate, Samples: samples}.Bytes(), false)
	if err == nil {
		// Usage is reported per frame sent, so a Write that fails midway
		// still accounts for the audio that went out.
		s.cfg.report("seconds", float64(len(samples))/float64(s.cfg.rate))
	}
	return err
}

func (s *recStream) control(ctx context.Context, typ string) error {
	return s.write(ctx, websocket.MessageText, []byte(`{"type":"`+typ+`"}`), typ == "KeepAlive")
}

// Write converts p to the stream's rate and sends it; it blocks until the
// socket accepts the audio.
func (s *recStream) Write(ctx context.Context, p audio.PCM) error {
	if err := s.state(); err != nil {
		return err
	}
	for _, f := range s.chunker.Push(p) {
		if err := s.sendAudio(ctx, f); err != nil {
			return err
		}
		s.sent = true
	}
	return nil
}

// CloseSend sends the rest of the audio, then Finalize and CloseStream, and
// starts waiting for the server's closing Metadata message.
func (s *recStream) CloseSend(ctx context.Context) error {
	s.mu.Lock()
	if s.sendClose && !s.closed {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if err := s.state(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("deepgram: close send: %w", err) // nothing has changed: CloseSend can be called again
	}
	rest := s.chunker.Rest()
	s.mu.Lock()
	s.sendClose = true
	s.lastRecv = s.cfg.clk.Now()
	s.mu.Unlock()
	if !s.sent && len(rest) == 0 {
		// Nothing was said: there is nothing to flush.
		s.q.close(nil)
		s.shutdown()
		return nil
	}
	if len(rest) > 0 {
		if err := s.sendAudio(ctx, rest); err != nil {
			return err
		}
	}
	for _, typ := range []string{"Finalize", "CloseStream"} {
		if err := s.control(ctx, typ); err != nil {
			return err
		}
	}
	go s.flushWatch()
	return nil
}

// flushWatch ends the stream when the server has been silent for the flush
// timeout after CloseSend. Any server message moves the deadline, so a server
// that is still working through the audio is not cut off. It only flags the
// timeout and tears the socket down; the reader then delivers the held-back
// segments and fails the stream (see readEnded).
func (s *recStream) flushWatch() {
	for {
		s.mu.Lock()
		wait := s.cfg.flush - s.cfg.clk.Now().Sub(s.lastRecv)
		if wait <= 0 {
			s.timedOut = true
		}
		s.mu.Unlock()
		if wait <= 0 {
			s.cfg.debug("flush timeout")
			s.shutdown()
			return
		}
		select {
		case <-s.stop:
			return
		case <-s.cfg.clk.After(wait):
		}
	}
}

// keepAlive sends a KeepAlive message whenever the stream has been idle for
// the configured time, until CloseSend.
func (s *recStream) keepAlive(ctx context.Context) {
	iv := s.cfg.keepAlive
	for {
		// Wake when the stream would have been idle for iv since the last
		// write (a write moves the deadline), so the gap never exceeds iv.
		s.mu.Lock()
		wait := iv - s.cfg.clk.Now().Sub(s.lastWrite)
		stop := s.closed || s.sendClose
		s.mu.Unlock()
		if stop {
			return
		}
		if wait <= 0 {
			if err := s.control(ctx, "KeepAlive"); err != nil {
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

// Events yields transcripts in order; see [Client.Recognize].
func (s *recStream) Events(ctx context.Context) iter.Seq2[speech.Event, error] {
	return func(yield func(speech.Event, error) bool) {
		for {
			ev, ok, err := s.q.pop(ctx)
			if !ok {
				if err != nil {
					yield(speech.Event{}, err)
				}
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
	}
}

// Close ends the session; it is idempotent.
func (s *recStream) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.q.close(nil)
	s.shutdown()
	<-s.done
	return nil
}

func (s *recStream) shutdown() {
	s.cancel()
	_ = s.conn.CloseNow()
}

func (s *recStream) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
	s.q.close(err)
}

// run reads the socket until the stream is over.
func (s *recStream) run(ctx context.Context) {
	defer close(s.done)
	var wg sync.WaitGroup
	if s.cfg.keepAlive > 0 {
		wg.Go(func() { s.keepAlive(ctx) })
	}
	s.read(ctx)
	s.shutdown()
	wg.Wait()
}

func (s *recStream) read(ctx context.Context) {
	for {
		typ, data, err := s.conn.Read(ctx)
		if err != nil {
			s.readEnded(ctx, err)
			return
		}
		s.mu.Lock()
		s.lastRecv = s.cfg.clk.Now()
		s.mu.Unlock()
		if typ != websocket.MessageText {
			continue
		}
		var m wireMsg
		if err := json.Unmarshal(data, &m); err != nil {
			s.cfg.debug("ignoring undecodable message", "bytes", len(data))
			continue
		}
		if s.handle(&m) {
			return
		}
	}
}

// handle processes one message and reports whether the stream is over.
func (s *recStream) handle(m *wireMsg) bool {
	switch m.Type {
	case "Results":
		var ch wireChannel
		if json.Unmarshal(m.Channel, &ch) != nil {
			return false
		}
		s.results(m, ch.best())
	case "UtteranceEnd":
		s.flush()
	case "SpeechStarted":
		s.q.push(speech.Event{Kind: speech.SpeechStarted})
	case "Metadata":
		s.mu.Lock()
		closing := s.sendClose
		s.mu.Unlock()
		if closing {
			s.flush()
			s.q.close(nil) // the end we asked for
			return true
		}
	case "Error":
		s.flush()
		code := firstOf(m.Code, m.Variant)
		pe := s.cfg.providerErr(0, code, firstOf(m.Description, m.Message))
		s.fail(pe)
		return true
	}
	return false
}

// results folds one Results message into the utterance being assembled.
func (s *recStream) results(m *wireMsg, alt wireAlternative) {
	text := alt.Transcript
	if len(alt.Languages) > 0 {
		s.lang = alt.Languages[0]
	}
	if !m.IsFinal && !m.SpeechFinal {
		if !speech.Blank(text) {
			s.q.push(speech.Event{Kind: speech.Partial, Text: join(append(slices.Clip(s.segs), text)), Language: s.language()})
		}
		return
	}
	if !speech.Blank(text) {
		s.segs = append(s.segs, text)
		s.words = append(s.words, words(alt.Words)...)
	}
	if m.SpeechFinal || m.FromFinalize {
		s.flush()
		return
	}
	if len(s.segs) > 0 {
		s.q.push(speech.Event{Kind: speech.Partial, Text: join(s.segs), Language: s.language()})
	}
}

// language returns the language to report: the one the server named, else
// the configured one.
func (s *recStream) language() string {
	if s.lang != "" {
		return s.lang
	}
	if s.cfg.lang == "multi" {
		return ""
	}
	return s.cfg.lang
}

// flush delivers the utterance assembled so far as a final, if there is one.
func (s *recStream) flush() {
	if len(s.segs) == 0 {
		return
	}
	s.q.push(speech.Event{Kind: speech.Final, Text: join(s.segs), Words: s.words, Language: s.language()})
	s.segs, s.words, s.lang = nil, nil, ""
}

// readEnded handles a failed socket read.
func (s *recStream) readEnded(ctx context.Context, err error) {
	s.mu.Lock()
	closed, flushing, timedOut := s.closed, s.sendClose, s.timedOut
	s.mu.Unlock()
	switch {
	case timedOut:
		s.flush() // what the server already finalized is not lost
		pe := s.cfg.providerErr(0, "flush_timeout", "the server went quiet before its closing message; the end of the transcript may be missing")
		pe.Err = speech.ErrUnavailable
		s.fail(pe)
	case closed:
		s.q.close(nil)
	case ctx.Err() != nil:
		s.fail(fmt.Errorf("deepgram: %w", ctx.Err()))
	case websocket.CloseStatus(err) == websocket.StatusNormalClosure:
		s.flush()
		if flushing {
			s.q.close(nil)
			return
		}
		pe := s.cfg.providerErr(0, "closed", "session closed by the server")
		pe.Err = speech.ErrSessionEnded
		s.fail(pe)
	default:
		s.flush()
		s.fail(s.cfg.closeErr(err))
	}
}
