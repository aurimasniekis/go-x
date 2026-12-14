package elevenlabs_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
)

// TestRedirectNeverForwardsKey: a base URL that redirects to another host
// must not make the API key follow, on any call.
func TestRedirectNeverForwardsKey(t *testing.T) {
	t.Parallel()
	var leaked atomic.Bool
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("xi-api-key") != "" {
			leaked.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"voices":[]}`))
	}))
	defer evil.Close()
	api := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", evil.URL+r.URL.RequestURI())
		w.WriteHeader(http.StatusFound)
	}))
	for name, call := range map[string]func(cl elevenlabs.Client) error{
		"voices": func(cl elevenlabs.Client) error { _, err := cl.Voices(t.Context()); return err },
		"synthesize": func(cl elevenlabs.Client) error {
			_, err := cl.Synthesize(t.Context(), "hi")
			return err
		},
		"transcribe": func(cl elevenlabs.Client) error {
			_, err := cl.Transcribe(t.Context(), silence(16000, 1600))
			return err
		},
		"recognize": func(cl elevenlabs.Client) error {
			s, err := cl.Recognize(t.Context())
			if s != nil {
				_ = s.Close()
			}
			return err
		},
		"synthesize stream": func(cl elevenlabs.Client) error {
			s, err := cl.SynthesizeStream(t.Context())
			if err != nil {
				return err
			}
			defer func() { _ = s.Close() }()
			return s.Write(t.Context(), "hi")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := call(newClient(t, api)); err == nil {
				t.Error("a redirect was accepted")
			}
		})
	}
	if leaked.Load() {
		t.Error("the API key reached the redirect target")
	}
}

// TestRedirectKeepsCustomClient: the caller's client is copied, not changed.
func TestRedirectKeepsCustomClient(t *testing.T) {
	t.Parallel()
	var called atomic.Bool
	hc := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		called.Store(true)
		return nil, errors.New("boom")
	})}
	cl, err := elevenlabs.New(testKey, elevenlabs.WithHTTPClient(hc))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Voices(t.Context()); err == nil || !called.Load() {
		t.Errorf("err = %v, transport called = %v", err, called.Load())
	}
	if hc.CheckRedirect != nil {
		t.Error("the caller's client was modified")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// drainFinals collects the events of s in the background and advances clk
// once want finals are in, until the stream has ended. Nothing depends on a
// wall-clock window: the quiet timer only fires when the fake clock says so.
func drainFinals(t *testing.T, s speech.RecognitionStream, clk *clock.Fake, want int32) (texts []string, err error) {
	t.Helper()
	type res struct {
		texts []string
		err   error
	}
	done := make(chan res, 1)
	var seen atomic.Int32
	go func() {
		var r res
		for ev, err := range s.Events(t.Context()) {
			if err != nil {
				r.err = err
				break
			}
			if ev.Kind == speech.Final {
				r.texts = append(r.texts, ev.Text)
				seen.Add(1)
			}
		}
		done <- r
	}()
	for {
		select {
		case r := <-done:
			return r.texts, r.err
		case <-t.Context().Done():
			t.Fatal("stream did not end")
		case <-time.After(time.Millisecond):
			if seen.Load() >= want { // everything expected is in: let the quiet window pass
				clk.Advance(elevenlabs.DefaultFlushQuiet)
			}
		}
	}
}

// TestRecognizeLateTurnCommit: commits of earlier turns are still in flight
// at CloseSend; every transcript up to the last one must arrive.
func TestRecognizeLateTurnCommit(t *testing.T) {
	t.Parallel()
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			if m["commit"] == true {
				sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": "first turn"})
				sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": "second turn"})
			}
		}
	}))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, elevenlabs.WithClock(clk), elevenlabs.WithFlushTimeout(time.Hour)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), silence(16000, 16000))
	_ = s.CloseSend(t.Context())
	texts, err := drainFinals(t, s, clk, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 2 || texts[0] != "first turn" || texts[1] != "second turn" {
		t.Errorf("finals = %q", texts)
	}
}

// TestRecognizeTailPartialHoldsEnd: after a commit the server streams
// partials for the tail and commits it much later. The quiet timer must not
// end the stream while that partial is waiting for its commit.
func TestRecognizeTailPartialHoldsEnd(t *testing.T) {
	t.Parallel()
	armed := make(chan struct{})
	release := make(chan struct{})
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			if m["commit"] != true {
				continue
			}
			sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": "first turn"})
			select {
			case <-armed:
			case <-ctx.Done():
				return
			}
			sendMsg(ctx, c, map[string]any{"message_type": "partial_transcript", "text": "the tail"})
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": "the tail of it"})
		}
	}))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, elevenlabs.WithClock(clk), elevenlabs.WithFlushTimeout(time.Hour)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), silence(16000, 16000))
	_ = s.CloseSend(t.Context())
	// Flush deadline plus the quiet timer armed by the first commit.
	if err := clk.AwaitWaiters(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	close(armed)
	var released atomic.Bool
	got := make(chan []string, 1)
	go func() {
		var texts []string
		for ev, err := range s.Events(t.Context()) {
			if err != nil {
				break
			}
			if ev.Kind == speech.Final {
				texts = append(texts, ev.Text)
			}
			if ev.Kind == speech.Partial {
				// The quiet window passes with the partial still pending.
				clk.Advance(5 * time.Second)
				close(release)
				released.Store(true)
			}
		}
		got <- texts
	}()
	var texts []string
	for texts == nil {
		select {
		case texts = <-got:
		case <-t.Context().Done():
			t.Fatal("stream did not end")
		case <-time.After(time.Millisecond):
			if released.Load() { // the tail is committed: let the quiet window pass
				clk.Advance(elevenlabs.DefaultFlushQuiet)
			}
		}
	}
	if len(texts) != 2 || texts[1] != "the tail of it" {
		t.Errorf("finals = %q, want both turns", texts)
	}
}

// TestRecognizeUncommittedPartialIsAnError: a partial that never gets its
// commit ends with the flush timeout error, not a clean end.
func TestRecognizeUncommittedPartialIsAnError(t *testing.T) {
	t.Parallel()
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			if m["commit"] == true {
				sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": "first turn"})
				sendMsg(ctx, c, map[string]any{"message_type": "partial_transcript", "text": "never committed"})
			}
		}
	}))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, elevenlabs.WithClock(clk), elevenlabs.WithFlushTimeout(30*time.Second)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), silence(16000, 16000))
	_ = s.CloseSend(t.Context())
	var last error
	for ev, err := range s.Events(t.Context()) {
		if err != nil {
			last = err
			break
		}
		if ev.Kind == speech.Partial {
			clk.Advance(31 * time.Second)
		}
	}
	if !errors.Is(last, speech.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", last)
	}
}

// TestRecognizeFlushTimeoutWhileTalking: a server that keeps committing past
// the flush timeout leaves the end of the transcript outstanding: an error.
func TestRecognizeFlushTimeoutWhileTalking(t *testing.T) {
	t.Parallel()
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			if m["commit"] == true {
				for ctx.Err() == nil {
					sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": "more"})
					time.Sleep(5 * time.Millisecond)
				}
			}
		}
	}))
	s, err := newClient(t, srv, elevenlabs.WithFlushTimeout(150*time.Millisecond), elevenlabs.WithFlushQuiet(time.Hour)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), silence(16000, 1600))
	_ = s.CloseSend(t.Context())
	if _, err := events(t, s); !errors.Is(err, speech.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

// TestStreamCancelEndsWithError: canceling the stream's context while the
// reader waits on a full chunk buffer must not look like a complete take.
func TestStreamCancelEndsWithError(t *testing.T) {
	t.Parallel()
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		_, _ = readMsg(ctx, c)
		for range 100 {
			sendMsg(ctx, c, map[string]any{"audio": pcmB64(240)})
		}
		<-ctx.Done()
	}))
	ctx, cancel := context.WithCancel(t.Context())
	s, err := newClient(t, srv, elevenlabs.WithOutputRate(24000)).SynthesizeStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	time.Sleep(300 * time.Millisecond) // the buffer fills up
	cancel()
	time.Sleep(100 * time.Millisecond)
	var last error
	for _, err := range s.Chunks(t.Context()) {
		if err != nil {
			last = err
			break
		}
	}
	if !errors.Is(last, context.Canceled) {
		t.Errorf("Chunks ended with %v, want context.Canceled", last)
	}
}

// TestSpeechStreamChunkRelativeAlignment: the Text to Speech API reference
// times alignment from the returned chunk; every chunk then restarts near
// zero and is placed after the one before it.
func TestSpeechStreamChunkRelativeAlignment(t *testing.T) {
	t.Parallel()
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			if txt, ok := m["text"].(string); ok && txt == "" {
				for _, ch := range []string{"H", "i", "!"} {
					sendMsg(ctx, c, map[string]any{"audio": pcmB64(2400), "alignment": map[string]any{
						"chars": []string{ch}, "charStartTimesMs": []float64{0}, "charDurationsMs": []float64{100},
					}})
				}
				sendMsg(ctx, c, map[string]any{"isFinal": true})
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	s, err := newClient(t, srv, elevenlabs.WithModel("eleven_flash_v2_5"), elevenlabs.WithKeepAlive(0)).SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), "Hi!")
	_ = s.CloseSend(t.Context())
	chunks, err := collect(t, s)
	if err != nil || len(chunks) != 3 {
		t.Fatalf("chunks = %d, %v", len(chunks), err)
	}
	for i, c := range chunks {
		if want := time.Duration(i) * 100 * time.Millisecond; c.Align[0].Start != want || c.Align[0].End != want+100*time.Millisecond {
			t.Errorf("chunk %d align = %+v, want start %v", i, c.Align[0], want)
		}
	}
}

// TestSpeechStreamChunkRelativeUsesEmittedAudio: chunks hold more audio than
// their one character spans (trailing silence); the next chunk starts after
// the audio, not after the character.
func TestSpeechStreamChunkRelativeUsesEmittedAudio(t *testing.T) {
	t.Parallel()
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			if txt, ok := m["text"].(string); ok && txt == "" {
				for _, st := range []float64{0, 0, 150} {
					sendMsg(ctx, c, map[string]any{"audio": pcmB64(4800), "alignment": map[string]any{
						"chars": []string{"a"}, "charStartTimesMs": []float64{st}, "charDurationsMs": []float64{100},
					}})
				}
				sendMsg(ctx, c, map[string]any{"isFinal": true})
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	s, err := newClient(t, srv, elevenlabs.WithModel("eleven_flash_v2_5"), elevenlabs.WithKeepAlive(0)).SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), "aaa")
	_ = s.CloseSend(t.Context())
	chunks, err := collect(t, s)
	if err != nil || len(chunks) != 3 {
		t.Fatalf("chunks = %d, %v", len(chunks), err)
	}
	// 200 ms of audio per chunk; the third has 150 ms of leading silence.
	for i, want := range []time.Duration{0, 200 * time.Millisecond, 550 * time.Millisecond} {
		if got := chunks[i].Align[0].Start; got != want {
			t.Errorf("chunk %d start = %v, want %v", i, got, want)
		}
	}
}

// TestStreamKeepAliveAfterWrite: a write moves the keep-alive deadline, so
// the gap between messages never exceeds the interval.
func TestStreamKeepAliveAfterWrite(t *testing.T) {
	t.Parallel()
	got := make(chan map[string]any, 8)
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			got <- m
		}
	}))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, elevenlabs.WithModel("eleven_v3"), elevenlabs.WithClock(clk), elevenlabs.WithKeepAlive(5*time.Second)).SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	<-got // voices
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3 * time.Second)
	if err := s.Write(t.Context(), "hello there"); err != nil {
		t.Fatal(err)
	}
	<-got // the text, at t=3s
	clk.Advance(2 * time.Second)
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		t.Fatalf("keep-alive %v only 2s after a write", m)
	case <-time.After(100 * time.Millisecond):
	}
	clk.Advance(3 * time.Second) // 5s after the write
	select {
	case m := <-got:
		if m["keep_alive"] != true {
			t.Errorf("message = %v", m)
		}
	case <-t.Context().Done():
		t.Fatal("no keep-alive")
	}
}

// TestSpeechStreamUsageCountsText: the separator added to each write is not
// billable text.
func TestSpeechStreamUsageCountsText(t *testing.T) {
	t.Parallel()
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			if txt, ok := m["text"].(string); ok && txt == "" {
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	var total float64
	cl := newClient(t, srv, elevenlabs.WithModel("eleven_flash_v2_5"), elevenlabs.WithKeepAlive(0),
		elevenlabs.WithUsage(func(u speech.Usage) { total += u.Amount }))
	s, err := cl.SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), "Hello")
	_ = s.Write(t.Context(), "world")
	_ = s.CloseSend(t.Context())
	_, _ = collect(t, s)
	if total != 10 {
		t.Errorf("usage = %v characters, want 10", total)
	}
}

// TestClassifyPrefersCodeAndStatus: the message text is only a fallback.
func TestClassifyPrefersCodeAndStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code int
		body string
		want error
	}{
		{"credits in a 400", 400, `{"detail":{"status":"invalid_request","message":"out of credits? no"}}`, speech.ErrInvalidRequest},
		{"credits in a codeless 400", 400, `{"detail":"your credits are mentioned in the sample"}`, speech.ErrInvalidRequest},
		{"429 mentioning api key", 429, `{"detail":{"status":"too_many_requests","message":"api key limit"}}`, speech.ErrRateLimited},
		{"401 try again", 401, `{"detail":"please try again"}`, speech.ErrUnauthorized},
		{"quota code", 401, `{"detail":{"status":"quota_exceeded","message":"x"}}`, speech.ErrQuotaExceeded},
		{"500 mentioning quota", 500, `{"detail":"quota of workers"}`, speech.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := serve(t, status(tc.code, tc.body))
			if _, err := newClient(t, srv).Voices(t.Context()); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// Canceling the context of one Write or CloseSend must neither end the
// session nor turn into a provider failure.
func TestRecognizeCanceledWriteKeepsSession(t *testing.T) {
	t.Parallel()
	for range 20 {
		rec := &recorder{}
		srv := serve(t, scribe(t, rec, nil))
		s, err := newClient(t, srv).Recognize(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.Write(cctx, silence(16000, 1600)); !errors.Is(err, context.Canceled) || errors.Is(err, speech.ErrUnavailable) {
			t.Fatalf("Write(canceled) = %v", err)
		}
		if err := s.Write(t.Context(), silence(16000, 1600)); err != nil {
			t.Fatalf("next Write = %v", err)
		}
		if err := s.CloseSend(cctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("CloseSend(canceled) = %v", err)
		}
		if err := s.CloseSend(t.Context()); err != nil {
			t.Fatalf("CloseSend = %v", err)
		}
		if got, err := events(t, s); err != nil || len(got) == 0 {
			t.Fatalf("events = %v, %v", got, err)
		}
		_ = s.Close()
	}
}

// The same for the synthesis stream, plus: no keep-alive follows the closing
// message.
func TestStreamCanceledWriteKeepsSession(t *testing.T) {
	t.Parallel()
	for _, model := range []string{"eleven_v3", "eleven_multilingual_v2"} {
		t.Run(model, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var msgs []map[string]any
			handlerDone := make(chan struct{})
			srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
				defer close(handlerDone)
				for {
					m, err := readMsg(ctx, c)
					if err != nil {
						return
					}
					mu.Lock()
					msgs = append(msgs, m)
					mu.Unlock()
				}
			}))
			clk := clock.NewFake(time.Unix(0, 0))
			s, err := newClient(t, srv, elevenlabs.WithModel(model), elevenlabs.WithClock(clk), elevenlabs.WithKeepAlive(5*time.Second)).SynthesizeStream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if err := clk.AwaitWaiters(t.Context(), 1); err != nil { // the keep-alive goroutine is running
				t.Fatal(err)
			}
			cctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := s.Write(cctx, "hello there"); !errors.Is(err, context.Canceled) || errors.Is(err, speech.ErrUnavailable) {
				t.Fatalf("Write(canceled) = %v", err)
			}
			if err := s.Write(t.Context(), "hello there, friend"); err != nil {
				t.Fatalf("next Write = %v", err)
			}
			if err := s.CloseSend(cctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("CloseSend(canceled) = %v", err)
			}
			if err := s.CloseSend(t.Context()); err != nil {
				t.Fatalf("CloseSend = %v", err)
			}
			// The keep-alive timer has been waiting since the start; let it
			// fire after the closing message: it must stop instead of sending.
			clk.Advance(5 * time.Second)
			for clk.Waiters() != 0 {
				if t.Context().Err() != nil {
					t.Fatal("keep-alive goroutine still waiting")
				}
				time.Sleep(time.Millisecond)
			}
			_ = s.Close()
			<-handlerDone
			mu.Lock()
			defer mu.Unlock()
			closing := -1
			for i, m := range msgs {
				if m["close_socket"] == true || m["text"] == "" {
					closing = i
				}
			}
			if closing < 0 {
				t.Fatalf("no closing message in %v", msgs)
			}
			if closing != len(msgs)-1 {
				t.Errorf("messages after the closing one: %v", msgs[closing+1:])
			}
		})
	}
}

// Writing to a closed stream reports speech.ErrClosed, not a ctx or
// provider error.
func TestWriteAfterCloseIsErrClosed(t *testing.T) {
	t.Parallel()
	srv := serve(t, scribe(t, &recorder{}, nil))
	rs, err := newClient(t, srv).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = rs.Close()
	if err := rs.Write(t.Context(), silence(16000, 1600)); !errors.Is(err, speech.ErrClosed) {
		t.Errorf("Recognize Write after Close = %v", err)
	}

	ss, err := newClient(t, serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			if _, err := readMsg(ctx, c); err != nil {
				return
			}
		}
	}))).SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = ss.Close()
	if err := ss.Write(t.Context(), "hello"); !errors.Is(err, speech.ErrClosed) {
		t.Errorf("SynthesizeStream Write after Close = %v", err)
	}
}

// A write to a connection the server has dropped fails with an error instead
// of hanging, and keeps failing.
func TestWriteToDroppedConnectionFails(t *testing.T) {
	t.Parallel()
	drop := wsHandler(t, func(context.Context, *http.Request, *websocket.Conn) {})
	rs, err := newClient(t, serve(t, drop)).Recognize(t.Context())
	if err != nil {
		t.Skipf("handshake: %v", err)
	}
	defer func() { _ = rs.Close() }()
	var werr error
	for i := 0; i < 500 && werr == nil && t.Context().Err() == nil; i++ {
		werr = rs.Write(t.Context(), silence(16000, 1600))
		time.Sleep(time.Millisecond)
	}
	if werr == nil {
		t.Error("Recognize Write to a dropped connection never failed")
	}

	ss, err := newClient(t, serve(t, drop)).SynthesizeStream(t.Context())
	if err != nil {
		t.Skipf("handshake: %v", err)
	}
	defer func() { _ = ss.Close() }()
	werr = nil
	for i := 0; i < 500 && werr == nil && t.Context().Err() == nil; i++ {
		werr = ss.Write(t.Context(), "hello")
		time.Sleep(time.Millisecond)
	}
	if werr == nil {
		t.Error("SynthesizeStream Write to a dropped connection never failed")
	}
}
