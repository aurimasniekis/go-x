package deepgram_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/deepgram"
	"github.com/aurimasniekis/go-x/speech"
)

// A flush timeout delivers the segments the server already finalized before
// it fails the stream.
func TestFlushTimeoutDeliversFinalizedSegments(t *testing.T) {
	t.Parallel()
	srv := serve(t, listen(t, &recorder{}, func(s socket, m incoming, nth int) bool {
		if m.binary && nth == 1 {
			s.send(result("finalized words", true, false))
			return true
		}
		return m.typ == "CloseStream" // the server stays busy: no Metadata
	}))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, deepgram.WithClock(clk), deepgram.WithKeepAlive(0)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := pull(t, s)
	_ = s.Write(t.Context(), frame())
	if ev := p.one(t); ev.Kind != speech.Partial {
		t.Fatalf("first event = %+v", ev)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(deepgram.DefaultFlushTimeout)
	got, err := p.rest()
	if len(got) != 1 || got[0].Kind != speech.Final || got[0].Text != "finalized words" {
		t.Errorf("events = %+v, want one Final", got)
	}
	var pe *speech.ProviderError
	if !errors.As(err, &pe) || pe.Code != "flush_timeout" || !errors.Is(err, speech.ErrUnavailable) {
		t.Errorf("err = %v", err)
	}
}

// Server messages after CloseSend restart the flush timer.
func TestFlushTimeoutFollowsServerProgress(t *testing.T) {
	t.Parallel()
	more := make(chan struct{})
	srv := serve(t, listen(t, &recorder{}, func(s socket, m incoming, _ int) bool {
		if m.typ != "CloseStream" {
			return false
		}
		s.send(result("one", true, true))
		<-more
		s.send(result("two", true, true))
		<-more
		s.send(typed("Metadata"))
		s.closeNormally()
		return true
	}))
	defer close(more)
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, deepgram.WithClock(clk), deepgram.WithKeepAlive(0)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := pull(t, s)
	_ = s.Write(t.Context(), frame())
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if ev := p.one(t); ev.Text != "one" {
		t.Fatalf("ev = %+v", ev)
	}
	clk.Advance(6 * time.Second)
	more <- struct{}{}
	if ev := p.one(t); ev.Text != "two" { // progress at t=6s
		t.Fatalf("ev = %+v", ev)
	}
	clk.Advance(5 * time.Second) // t=11s: 5s after the last message
	more <- struct{}{}
	got, err := p.rest()
	if err != nil {
		t.Errorf("stream cut with %v although the server sent results 5s earlier (events after: %+v)", err, got)
	}
}

// Canceling the context of one Write must not end the session or turn into
// a provider failure.
func TestCanceledWriteKeepsSession(t *testing.T) {
	t.Parallel()
	for range 20 {
		rec := &recorder{}
		srv := serve(t, listen(t, rec, nil))
		s, err := newClient(t, srv, deepgram.WithKeepAlive(0)).Recognize(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.Write(cctx, frame()); !errors.Is(err, context.Canceled) || errors.Is(err, speech.ErrUnavailable) {
			t.Fatalf("Write(canceled) = %v", err)
		}
		if err := s.Write(t.Context(), frame()); err != nil {
			t.Fatalf("next Write = %v", err)
		}
		if err := s.CloseSend(cctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("CloseSend(canceled) = %v", err)
		}
		if err := s.CloseSend(t.Context()); err != nil {
			t.Fatalf("CloseSend = %v", err)
		}
		if _, err := events(t, s); err != nil {
			t.Fatalf("Events err = %v", err)
		}
		_ = s.Close()
	}
}

// No KeepAlive follows CloseStream.
func TestNoKeepAliveAfterCloseSend(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, listen(t, rec, nil))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, deepgram.WithClock(clk), deepgram.WithKeepAlive(3*time.Second)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), frame())
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Second) // past the keep-alive interval, short of the flush timeout
	if _, err := events(t, s); err != nil {
		t.Fatal(err)
	}
	ctl := rec.controls()
	for i, c := range ctl {
		if c == "CloseStream" && i != len(ctl)-1 {
			t.Errorf("controls = %v: message after CloseStream", ctl)
		}
	}
}

// Usage is reported per frame sent, including the audio CloseSend flushes.
func TestUsagePerFrame(t *testing.T) {
	t.Parallel()
	srv := serve(t, listen(t, &recorder{}, nil))
	var total float64
	var n int
	s, err := newClient(t, srv, deepgram.WithKeepAlive(0), deepgram.WithUsage(func(u speech.Usage) { total += u.Amount; n++ })).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), audioOf(4000)) // 250 ms: two full frames and a rest
	if n != 2 {
		t.Errorf("after Write: %d reports, want 2 (only sent frames)", n)
	}
	_ = s.CloseSend(t.Context())
	if _, err := events(t, s); err != nil {
		t.Fatal(err)
	}
	if total < 0.249 || total > 0.251 {
		t.Errorf("total = %v, want 0.25", total)
	}
}

func audioOf(n int) audio.PCM { return audio.PCM{Rate: 16000, Samples: make([]int16, n)} }

// An undecodable 2xx body is a provider fault, not a bare error.
func TestTranscribeDecodeErrorIsProviderError(t *testing.T) {
	t.Parallel()
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	_, err := newClient(t, srv).Transcribe(t.Context(), frame())
	var pe *speech.ProviderError
	if !errors.As(err, &pe) || !errors.Is(err, speech.ErrUnavailable) {
		t.Errorf("err = %v, want a *ProviderError wrapping ErrUnavailable", err)
	}
}

// The base URL is logged without userinfo.
func TestLogValueStripsUserinfo(t *testing.T) {
	t.Parallel()
	c, err := deepgram.New(testKey, deepgram.WithBaseURL("https://user:hunter2@proxy.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	got := c.LogValue().Resolve().String()
	if strings.Contains(got, "hunter2") || strings.Contains(got, "user:") {
		t.Errorf("LogValue = %s", got)
	}
}

// The language of one utterance does not leak into the next.
func TestLanguageIsPerUtterance(t *testing.T) {
	t.Parallel()
	srv := serve(t, listen(t, &recorder{}, scripted([]any{
		resultWith(true, true, map[string]any{"transcript": "hallo", "languages": []string{"de"}}),
		result("hello", true, true),
	}, nil)))
	s, err := newClient(t, srv, deepgram.WithKeepAlive(0), deepgram.WithLanguage("multi")).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := pull(t, s)
	_ = s.Write(t.Context(), frame())
	first := p.one(t)
	_ = s.Write(t.Context(), frame())
	second := p.one(t)
	if first.Language != "de" || second.Language != "" {
		t.Errorf("languages = %q, %q; want de and empty", first.Language, second.Language)
	}
}
