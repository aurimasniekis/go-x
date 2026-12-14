package elevenlabs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// Recognize opens a Scribe realtime session ([DefaultRealtimeModel] unless
// [WithRealtimeModel] says otherwise) and returns once the WebSocket is
// connected. Handshake failures are returned here as [*speech.ProviderError]s
// ([speech.ErrUnauthorized] for a bad key and so on), which lets
// [speech.Resilient] switch to a fallback.
//
// Write accepts audio of any rate; it is converted to 16 kHz and sent in
// 100 ms chunks. Scribe starts transcribing after about 2 seconds of audio.
// partial_transcript messages become [speech.Partial] events and
// committed_transcript messages [speech.Final] events (with [WithWords], the
// timestamped variant becomes the final and carries Words). With
// [CommitTurnPrediction] (the default for scribe_v3_live) every commit is a
// turn; with [CommitManual] transcripts are committed only at CloseSend.
//
// CloseSend sends the remaining audio with a commit and waits for the final
// transcript (at most [WithFlushTimeout]) before Events ends. With
// [CommitTurnPrediction] or [CommitVAD] that end is best effort (the server
// gives no end marker, so the stream ends when it has been quiet for
// [WithFlushQuiet] after a commit and no partial is waiting for one); use
// [CommitManual], or [Client.Transcribe] for a whole voice note, when the end
// must be deterministic. When the server
// ends the session normally, because of its time limit or too little audio
// activity, Events yields a [*speech.ProviderError] wrapping
// [speech.ErrSessionEnded], which [speech.Resilient] handles by reconnecting;
// it is not a failure of the provider.
func (c Client) Recognize(ctx context.Context) (speech.RecognitionStream, error) {
	cfg := c.c
	if cfg == nil {
		return nil, fmt.Errorf("elevenlabs: use New to create a Client: %w", speech.ErrInvalidOption)
	}
	q := url.Values{}
	q.Set("model_id", cfg.rtModel)
	q.Set("audio_format", "pcm_16000")
	q.Set("commit_strategy", string(cfg.strategy))
	if cfg.lang != "" {
		q.Set("language_code", cfg.lang)
	}
	if cfg.words {
		q.Set("include_timestamps", "true")
	}
	sctx, cancel := context.WithCancel(ctx)
	conn, resp, err := websocket.Dial( //nolint:bodyclose // a failed handshake body is closed by httpError; a successful one is handed to the websocket
		sctx, cfg.endpoint("/v1/speech-to-text/realtime", q, true), &websocket.DialOptions{
			HTTPClient: cfg.http,
			HTTPHeader: http.Header{"xi-api-key": {cfg.key}},
		})
	if err != nil {
		err = cfg.connectErr(sctx, resp, err)
		cancel()
		return nil, err
	}
	conn.SetReadLimit(readLimit)
	cfg.debug("recognition connected", "model", cfg.rtModel, "commit_strategy", string(cfg.strategy))
	s := &recStream{
		cfg:      cfg,
		sctx:     sctx,
		stop:     sctx.Done(),
		cancel:   cancel,
		conn:     conn,
		chunker:  audio.NewChunker(scribeRate, audio.DefaultChunkFrame),
		q:        newEventQueue(),
		done:     make(chan struct{}),
		activity: make(chan struct{}, 1),
	}
	go s.read(sctx)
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
	sent    bool // whether any audio was sent (Write goroutine only)

	mu        sync.Mutex
	closed    bool
	sendClose bool
	closeSent bool  // the closing commit is being or was written
	sawCommit bool  // a commit arrived after that
	pending   bool  // a partial arrived after the latest commit: its commit is still to come
	err       error // terminal error
	activity  chan struct{}
}

type audioChunk struct {
	MessageType string `json:"message_type"`
	Audio       string `json:"audio_base_64"`
	Commit      bool   `json:"commit"`
	SampleRate  int    `json:"sample_rate"`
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

// sendAudio writes one chunk. A canceled ctx is reported before anything is
// sent. The socket write itself runs on the session's context: the websocket
// library closes the whole connection when the context of a write ends,
// which would turn one canceled call into a dead session.
func (s *recStream) sendAudio(ctx context.Context, samples []int16, commit bool) error {
	b := audio.PCM{Rate: scribeRate, Samples: samples}.Bytes()
	msg, _ := json.Marshal(audioChunk{
		MessageType: "input_audio_chunk",
		Audio:       base64.StdEncoding.EncodeToString(b),
		Commit:      commit,
		SampleRate:  scribeRate,
	})
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	closed, terr := s.closed, s.err
	s.mu.Unlock()
	switch {
	case closed:
		return speech.ErrClosed
	case terr != nil:
		return terr
	case ctx.Err() != nil:
		return fmt.Errorf("elevenlabs: write: %w", ctx.Err())
	}
	if err := s.conn.Write(s.sctx, websocket.MessageText, msg); err != nil { //nolint:contextcheck // deliberately not the caller's ctx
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
	return nil
}

// Write converts p to 16 kHz and sends it; it blocks until the socket
// accepts the audio.
func (s *recStream) Write(ctx context.Context, p audio.PCM) error {
	if err := s.state(); err != nil {
		return err
	}
	for _, f := range s.chunker.Push(p) {
		if err := s.sendAudio(ctx, f, false); err != nil {
			return err
		}
		s.sent = true
	}
	s.cfg.report(speech.ServiceSTT, s.cfg.rtModel, "seconds", p.Duration().Seconds())
	return nil
}

// CloseSend sends the rest of the audio with a commit and starts waiting for
// the final transcript.
func (s *recStream) CloseSend(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("elevenlabs: close send: %w", err) // before anything is consumed: a retry still works
	}
	s.mu.Lock()
	if s.sendClose && !s.closed {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if err := s.state(); err != nil {
		return err
	}
	rest := s.chunker.Rest()
	s.mu.Lock()
	s.sendClose = true
	s.mu.Unlock()
	if !s.sent && len(rest) == 0 {
		// Nothing was said: there is nothing to commit.
		s.q.close(nil)
		s.shutdown()
		return nil
	}
	if len(rest) == 0 {
		rest = make([]int16, scribeRate/100) // 10 ms of silence carries the commit
	}
	s.mu.Lock()
	s.closeSent = true // before the write: the answer can beat its return
	s.mu.Unlock()
	if err := s.sendAudio(ctx, rest, true); err != nil {
		return err
	}
	go s.flushWatch()
	return nil
}

// notify tells flushWatch that the server said something after the closing
// commit.
func (s *recStream) notify() {
	select {
	case s.activity <- struct{}{}:
	default:
	}
}

// flushWatch ends the stream after CloseSend. With a server-side commit
// strategy several commits can follow the closing one (turns the server was
// still processing), so the end is the server going quiet after a commit,
// not the first commit. The protocol has no end marker, so this is best
// effort; but the stream never ends while a partial transcript is waiting
// for its commit. If the end has not come within the flush timeout, the
// stream ends with an error: the end of the transcript may be missing.
func (s *recStream) flushWatch() {
	deadline := s.cfg.clk.After(s.cfg.flush)
	var quiet <-chan time.Time
	for {
		select {
		case <-s.stop:
			return
		case <-deadline:
			s.cfg.debug("flush timeout")
			pe := s.cfg.providerErr(0, "flush_timeout", "no final transcript before the flush timeout; the end of the transcript may be missing")
			pe.Err = speech.ErrUnavailable
			s.fail(pe)
			s.shutdown()
			return
		case <-s.activity:
			s.mu.Lock()
			saw, pending := s.sawCommit, s.pending
			s.mu.Unlock()
			quiet = nil
			if saw && !pending {
				quiet = s.cfg.clk.After(s.cfg.quiet)
			}
		case <-quiet:
			s.mu.Lock()
			pending := s.pending
			s.mu.Unlock()
			if pending {
				quiet = nil // a tail is being transcribed: wait for its commit
				continue
			}
			s.q.close(nil)
			s.shutdown()
			return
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

// wireTranscript is one message of the realtime socket.
type wireTranscript struct {
	Type     string          `json:"message_type"`
	Text     string          `json:"text"`
	Language string          `json:"language_code"`
	Error    json.RawMessage `json:"error"`
	Words    []struct {
		Text    string  `json:"text"`
		Start   float64 `json:"start"`
		End     float64 `json:"end"`
		Type    string  `json:"type"`
		Speaker string  `json:"speaker_id"`
	} `json:"words"`
}

func (s *recStream) read(ctx context.Context) {
	defer close(s.done)
	defer s.shutdown()
	for {
		typ, data, err := s.conn.Read(ctx)
		if err != nil {
			s.readEnded(ctx, err)
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var m wireTranscript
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
func (s *recStream) handle(m *wireTranscript) bool {
	switch m.Type {
	case "partial_transcript":
		if !speech.Blank(m.Text) {
			s.mu.Lock()
			s.pending = true
			s.mu.Unlock()
			s.q.push(speech.Event{Kind: speech.Partial, Text: m.Text, Language: m.Language})
		}
		s.notify()
		return false
	case "committed_transcript", "committed_transcript_with_timestamps":
		// With WithWords only the timestamped variant is used, otherwise only
		// the plain one: the server sends both when timestamps are on.
		if (m.Type == "committed_transcript_with_timestamps") != s.cfg.words {
			return false
		}
		if !speech.Blank(m.Text) {
			ev := speech.Event{Kind: speech.Final, Text: m.Text, Language: m.Language}
			for _, w := range m.Words {
				if w.Type != "" && w.Type != "word" {
					continue
				}
				ev.Words = append(ev.Words, speech.Word{
					Text:    w.Text,
					Start:   time.Duration(w.Start * float64(time.Second)),
					End:     time.Duration(w.End * float64(time.Second)),
					Speaker: w.Speaker,
				})
			}
			s.q.push(ev)
		}
		s.mu.Lock()
		s.pending = false
		after := s.closeSent
		if after {
			s.sawCommit = true
		}
		s.mu.Unlock()
		if after {
			if s.cfg.strategy == CommitManual {
				s.q.close(nil) // the only commit is the one CloseSend sent
				return true
			}
			s.notify()
		}
		return false
	case "session_started":
		return false
	}
	if !strings.HasSuffix(m.Type, "error") && !isEndType(m.Type) && len(m.Error) == 0 {
		return false // an unknown informational message
	}
	msg, _ := messageOf(m.Error)
	if msg == "" {
		msg = m.Text
	}
	pe := s.cfg.providerErr(0, m.Type, msg)
	s.mu.Lock()
	flushing := s.sendClose
	if s.err == nil {
		s.err = pe
	}
	s.mu.Unlock()
	if flushing && errors.Is(pe, speech.ErrSessionEnded) {
		s.q.close(nil) // the end we asked for
		return true
	}
	s.q.close(pe)
	return true
}

// isEndType reports whether t is a message that ends the session normally.
func isEndType(t string) bool {
	return t == "session_time_limit_exceeded" || t == "insufficient_audio_activity"
}

// readEnded handles a failed socket read.
func (s *recStream) readEnded(ctx context.Context, err error) {
	s.mu.Lock()
	closed, flushing := s.closed, s.sendClose
	s.mu.Unlock()
	switch {
	case closed || ctx.Err() != nil:
		s.q.close(nil)
	case websocket.CloseStatus(err) == websocket.StatusNormalClosure:
		if flushing {
			s.q.close(nil)
			return
		}
		pe := s.cfg.providerErr(0, "closed", "session closed by the server")
		pe.Err = speech.ErrSessionEnded
		s.fail(pe)
	default:
		s.fail(s.cfg.closeErr(err))
	}
}

func (s *recStream) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
	s.q.close(err)
}
