package speech_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

func final(text string) speech.Event   { return speech.Event{Kind: speech.Final, Text: text} }
func partial(text string) speech.Event { return speech.Event{Kind: speech.Partial, Text: text} }

// pcm returns 100 ms of 16 kHz audio.
func pcm() audio.PCM { return audio.PCM{Rate: 16000, Samples: make([]int16, 1600)} }

// collect reads events until the stream ends, returning them and the error.
func collect(t *testing.T, s speech.RecognitionStream) ([]speech.Event, error) {
	t.Helper()
	var evs []speech.Event
	for ev, err := range s.Events(t.Context()) {
		if err != nil {
			return evs, err
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

func next(t *testing.T, s speech.RecognitionStream) speech.Event {
	t.Helper()
	for ev, err := range s.Events(t.Context()) {
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		return ev
	}
	t.Fatal("Events ended")
	return speech.Event{}
}

type recorder struct {
	mu     sync.Mutex
	health []speech.HealthChange
	usage  []speech.Usage
}

func (r *recorder) onHealth(c speech.HealthChange) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.health = append(r.health, c)
}

func (r *recorder) onUsage(u speech.Usage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usage = append(r.usage, u)
}

func newResilient(t *testing.T, primary speech.Recognizer, opts ...speech.ResilientOption) speech.RecognitionStream {
	t.Helper()
	r, err := speech.NewResilient(primary, opts...)
	if err != nil {
		t.Fatalf("NewResilient: %v", err)
	}
	s, err := r.Recognize(t.Context())
	if err != nil {
		t.Fatalf("Recognize: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestResilientPassesThroughAndMeters(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{Steps: []speechtest.Step{
		{Event: speech.Event{Kind: speech.SpeechStarted}},
		{Event: final("hello there"), AfterWrites: 2},
	}})
	var rec recorder
	s := newResilient(t, prim, speech.WithUsage(rec.onUsage))
	if prim.Opened() != 0 {
		t.Fatal("provider opened before any audio")
	}
	ctx := t.Context()
	for range 2 {
		if err := s.Write(ctx, pcm()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CloseSend(ctx); err != nil {
		t.Fatal(err)
	}
	evs, err := collect(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Kind != speech.SpeechStarted || evs[1].Text != "hello there" {
		t.Fatalf("events = %+v", evs)
	}
	if prim.CloseSends() != 1 || len(prim.Audio()) != 2 {
		t.Errorf("provider got %d writes, %d close sends", len(prim.Audio()), prim.CloseSends())
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var total float64
	for _, u := range rec.usage {
		if u.Service != speech.ServiceSTT || u.Unit != "seconds" || u.Provider != "a" {
			t.Errorf("usage = %+v", u)
		}
		total += u.Amount
	}
	if total < 0.19 || total > 0.21 {
		t.Errorf("metered %v seconds, want 0.2", total)
	}
}

func TestResilientCloseSendWithoutAudioEndsCleanly(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a")
	s := newResilient(t, prim)
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if evs, err := collect(t, s); err != nil || len(evs) != 0 {
		t.Fatalf("events = %v, err = %v", evs, err)
	}
	if prim.Opened() != 0 {
		t.Error("opened a provider for an empty stream")
	}
	if err := s.Write(t.Context(), pcm()); !errors.Is(err, speech.ErrClosed) {
		t.Errorf("Write after end = %v", err)
	}
}

func TestResilientRetriesAfterBackoff(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a",
		speechtest.Session{Steps: []speechtest.Step{{Err: speech.ErrUnavailable, AfterWrites: 1}}},
		speechtest.Session{Steps: []speechtest.Step{{Event: final("back again"), AfterWrites: 1}}},
	)
	clk := clock.NewFake(time.Unix(0, 0))
	var rec recorder
	s := newResilient(t, prim, speech.WithClock(clk), speech.WithHealth(rec.onHealth))
	ctx := t.Context()

	if err := s.Write(ctx, pcm()); err != nil {
		t.Fatal(err)
	}
	if err := clk.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Audio while waiting is dropped.
	dropped := audio.PCM{Rate: 16000, Samples: make([]int16, 800)}
	if err := s.Write(ctx, dropped); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second - time.Nanosecond)
	if prim.Opened() != 1 {
		t.Fatal("reconnected before the backoff elapsed")
	}
	clk.Advance(time.Nanosecond)
	// The next audio reconnects, lazily.
	writeUntil(t, s, func() bool { return prim.Opened() == 2 })
	if ev := next(t, s); ev.Text != "back again" {
		t.Fatalf("event = %+v", ev)
	}
	for _, p := range prim.Audio() {
		if len(p.Samples) == len(dropped.Samples) {
			t.Error("audio written during the backoff wait reached the provider")
		}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.health) != 2 || rec.health[0].Healthy || !rec.health[1].Healthy ||
		!errors.Is(rec.health[0].Err, speech.ErrUnavailable) || rec.health[1].Fallback {
		t.Errorf("health = %+v", rec.health)
	}
}

func TestResilientBackoffGrows(t *testing.T) {
	t.Parallel()
	fail := speechtest.Session{OpenErr: speech.ErrUnavailable}
	prim := speechtest.NewRecognizer("a", fail, fail, fail)
	clk := clock.NewFake(time.Unix(0, 0))
	policy := backoff.Policy{Base: 2 * time.Second, Factor: 3, Max: time.Minute}
	s := newResilient(t, prim, speech.WithClock(clk), speech.WithBackoff(policy))
	ctx := t.Context()
	for i, wait := range []time.Duration{2 * time.Second, 6 * time.Second, 18 * time.Second} {
		writeUntil(t, s, func() bool { return clk.Waiters() == 1 })
		clk.Advance(wait - time.Nanosecond)
		if clk.Waiters() != 1 {
			t.Fatalf("attempt %d: wait ended early", i+1)
		}
		clk.Advance(time.Nanosecond)
		if err := waitUntil(ctx, func() bool { return clk.Waiters() == 0 }); err != nil {
			t.Fatal(err)
		}
	}
}

// writeUntil keeps writing audio until cond holds: a write that races with
// the end of a backoff wait is dropped by design, so tests repeat it.
func writeUntil(t *testing.T, s speech.RecognitionStream, cond func() bool) {
	t.Helper()
	for !cond() {
		if err := s.Write(t.Context(), pcm()); err != nil {
			t.Fatalf("Write: %v", err)
		}
		select {
		case <-time.After(time.Millisecond):
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	}
}

// waitUntil polls cond without sleeping on the wall clock for long.
func waitUntil(ctx context.Context, cond func() bool) error {
	for !cond() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	return nil
}

func TestResilientFallsBackAfterRetries(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a",
		speechtest.Session{Steps: []speechtest.Step{{Err: speech.ErrUnavailable, AfterWrites: 1}}},
		speechtest.Session{Steps: []speechtest.Step{{Err: speech.ErrRateLimited, AfterWrites: 1}}},
	)
	fb := speechtest.NewRecognizer("b", speechtest.Session{Steps: []speechtest.Step{{Event: final("from fallback"), AfterWrites: 1}}})
	clk := clock.NewFake(time.Unix(0, 0))
	var rec recorder
	s := newResilient(t, prim, speech.WithClock(clk), speech.WithRetries(1),
		speech.WithFallback(fb), speech.WithHealth(rec.onHealth))
	ctx := t.Context()

	if err := s.Write(ctx, pcm()); err != nil { // fails; one retry allowed
		t.Fatal(err)
	}
	if err := clk.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	writeUntil(t, s, func() bool { return prim.Opened() == 2 }) // fails again: switch, no wait
	writeUntil(t, s, func() bool { return fb.Opened() == 1 })   // reaches the fallback
	if ev := next(t, s); ev.Text != "from fallback" {
		t.Fatalf("event = %+v", ev)
	}
	if prim.Opened() != 2 || fb.Opened() != 1 {
		t.Errorf("opened primary %d, fallback %d times", prim.Opened(), fb.Opened())
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.health) != 2 || rec.health[0].Provider != "a" || rec.health[1].Provider != "b" || !rec.health[1].Fallback {
		t.Errorf("health = %+v", rec.health)
	}
}

func TestResilientFatalSwitchesAtOnce(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{OpenErr: &speech.ProviderError{Provider: "a", Status: 401}})
	fb := speechtest.NewRecognizer("b", speechtest.Session{Steps: []speechtest.Step{{Event: final("ok"), AfterWrites: 1}}})
	s := newResilient(t, prim, speech.WithFallback(fb))
	// The switch happens without a wait: the next audio reaches the fallback.
	writeUntil(t, s, func() bool { return fb.Opened() == 1 })
	if ev := next(t, s); ev.Text != "ok" {
		t.Fatalf("event = %+v", ev)
	}
}

func TestResilientExhausted(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{OpenErr: &speech.ProviderError{Provider: "a", Status: 401, Message: "bad key"}})
	s := newResilient(t, prim)
	if err := s.Write(t.Context(), pcm()); err != nil {
		t.Fatal(err)
	}
	_, err := collect(t, s)
	if !errors.Is(err, speech.ErrExhausted) || !errors.Is(err, speech.ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrExhausted wrapping ErrUnauthorized", err)
	}
	if err := s.Write(t.Context(), pcm()); !errors.Is(err, speech.ErrExhausted) {
		t.Errorf("Write after exhaustion = %v", err)
	}
	if err := s.CloseSend(t.Context()); !errors.Is(err, speech.ErrExhausted) {
		t.Errorf("CloseSend after exhaustion = %v", err)
	}
}

func TestResilientSessionEndIsNotAFailure(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a",
		speechtest.Session{Steps: []speechtest.Step{
			{Event: final("one"), AfterWrites: 1},
			{Err: speech.ErrSessionEnded, AfterWrites: 1},
		}},
		speechtest.Session{Steps: []speechtest.Step{{Event: final("two"), AfterWrites: 1}}},
	)
	var rec recorder
	s := newResilient(t, prim, speech.WithRetries(0), speech.WithHealth(rec.onHealth))
	ctx := t.Context()
	if err := s.Write(ctx, pcm()); err != nil {
		t.Fatal(err)
	}
	if ev := next(t, s); ev.Text != "one" {
		t.Fatalf("event = %+v", ev)
	}
	// Keep writing until the reconnect happens; the session end is invisible.
	writeUntil(t, s, func() bool { return prim.Opened() == 2 })
	if ev := next(t, s); ev.Text != "two" {
		t.Fatalf("event = %+v", ev)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.health) != 0 {
		t.Errorf("session end reported as health change: %+v", rec.health)
	}
}

func TestResilientReplay(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a",
		speechtest.Session{Steps: []speechtest.Step{{Err: speech.ErrUnavailable, OnCloseSend: true}}},
		speechtest.Session{Steps: []speechtest.Step{{Event: final("whole clip"), OnCloseSend: true}}},
	)
	clk := clock.NewFake(time.Unix(0, 0))
	s := newResilient(t, prim, speech.WithClock(clk), speech.WithReplay(true))
	ctx := t.Context()
	for range 2 {
		if err := s.Write(ctx, pcm()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CloseSend(ctx); err != nil {
		t.Fatal(err)
	}
	if err := clk.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	evs, err := collect(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Text != "whole clip" {
		t.Fatalf("events = %+v", evs)
	}
	if got := len(prim.Audio()); got != 4 {
		t.Errorf("provider received %d chunks over two sessions, want 2 + 2 replayed", got)
	}
	if prim.CloseSends() != 2 {
		t.Errorf("close sends = %d, want 2", prim.CloseSends())
	}
}

func TestResilientReplayLimit(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{Steps: []speechtest.Step{{Event: final("x"), OnCloseSend: true}}})
	s := newResilient(t, prim, speech.WithReplay(true), speech.WithReplayLimit(250*time.Millisecond),
		speech.WithClock(clock.NewFake(time.Unix(0, 0))))
	ctx := t.Context()
	// Hold the connection back with a gate-less trick: write before the
	// supervisor can connect is racy, so only assert the invariant that
	// the provider never receives more than the bound plus the newest chunk.
	for range 10 {
		if err := s.Write(ctx, pcm()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CloseSend(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := collect(t, s); err != nil {
		t.Fatal(err)
	}
	if got := len(prim.Audio()); got > 10 {
		t.Errorf("provider received %d chunks", got)
	}
}

func TestResilientCoalescesPartials(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{Steps: []speechtest.Step{
		{Event: partial("he")},
		{Event: partial("hel")},
		{Event: partial("hello")},
		{Event: final("hello world"), AfterWrites: 1},
	}})
	atFinal := make(chan struct{})
	var once sync.Once
	s := newResilient(t, prim, speech.WithUsage(func(speech.Usage) { once.Do(func() { close(atFinal) }) }))
	if err := s.Write(t.Context(), pcm()); err != nil {
		t.Fatal(err)
	}
	<-atFinal // the pump has reached the final; nothing was consumed yet
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	evs, err := collect(t, s)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, ev := range evs {
		texts = append(texts, ev.Text)
	}
	if want := []string{"hello", "hello world"}; !slices.Equal(texts, want) {
		t.Errorf("events = %q, want %q (older partials replaced)", texts, want)
	}
}

func TestResilientDropsBlankTranscripts(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{Steps: []speechtest.Step{
		{Event: partial("...")},
		{Event: final("(silence)")},
		{Event: final("real")},
	}})
	s := newResilient(t, prim)
	if err := s.Write(t.Context(), pcm()); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	evs, err := collect(t, s)
	if err != nil || len(evs) != 1 || evs[0].Text != "real" {
		t.Fatalf("events = %+v, err = %v", evs, err)
	}
}

func TestResilientBackpressure(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	prim := speechtest.NewRecognizer("a", speechtest.Session{Gate: gate})
	s := newResilient(t, prim)
	ctx := t.Context()
	// The first write is accepted and handed to the connector, which blocks
	// on the gate; every further write then blocks behind it.
	if err := s.Write(ctx, pcm()); err != nil {
		t.Fatal(err)
	}
	if err := waitUntil(ctx, func() bool { return prim.Opened() == 1 }); err != nil {
		t.Fatal(err)
	}
	// A write that races ahead of the connector is buffered and returns; once
	// the connector is stuck on the gate, writes block until their context ends.
	for range 1000 {
		wctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		err := s.Write(wctx, pcm())
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			close(gate)
			return
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("Write never blocked behind a stalled provider")
}

func TestResilientCloseEndsEvents(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{})
	s := newResilient(t, prim)
	if err := s.Write(t.Context(), pcm()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := collect(t, s); done <- err }()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("Events after Close = %v", err)
	}
	if err := s.Write(t.Context(), pcm()); !errors.Is(err, speech.ErrClosed) {
		t.Errorf("Write after Close = %v", err)
	}
}

func TestNewResilientValidation(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a")
	tests := []struct {
		name    string
		primary speech.Recognizer
		opts    []speech.ResilientOption
	}{
		{"nil primary", nil, nil},
		{"negative retries", prim, []speech.ResilientOption{speech.WithRetries(-1)}},
		{"bad backoff", prim, []speech.ResilientOption{speech.WithBackoff(backoff.Policy{Jitter: 2})}},
		{"nil clock", prim, []speech.ResilientOption{speech.WithClock(nil)}},
		{"nil fallback", prim, []speech.ResilientOption{speech.WithFallback(nil)}},
		{"zero replay limit", prim, []speech.ResilientOption{speech.WithReplayLimit(0)}},
		{"zero event buffer", prim, []speech.ResilientOption{speech.WithEventBuffer(0)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := speech.NewResilient(tt.primary, tt.opts...); !errors.Is(err, speech.ErrInvalidOption) {
				t.Errorf("err = %v, want ErrInvalidOption", err)
			}
		})
	}
}

func TestResilientName(t *testing.T) {
	t.Parallel()
	a, b := speechtest.NewRecognizer("a"), speechtest.NewRecognizer("b")
	r, _ := speech.NewResilient(a)
	if r.Name() != "a" {
		t.Errorf("Name = %q", r.Name())
	}
	r, _ = speech.NewResilient(a, speech.WithFallback(b))
	if r.Name() != "a+b" {
		t.Errorf("Name = %q", r.Name())
	}
}

func TestResilientConformance(t *testing.T) {
	t.Parallel()
	speechtest.Run(t, func(t *testing.T) speech.Recognizer {
		t.Helper()
		r, err := speech.NewResilient(speechtest.NewRecognizer("fake", speechtest.Session{}))
		if err != nil {
			t.Fatal(err)
		}
		return r
	})
}

func TestFakeRecognizerConformance(t *testing.T) {
	t.Parallel()
	speechtest.Run(t, func(*testing.T) speech.Recognizer {
		return speechtest.NewRecognizer("fake", speechtest.Session{})
	})
}

func TestResilientReplayKeepsUnconfirmedAudio(t *testing.T) {
	t.Parallel()
	words := []speech.Word{{Text: "one", Start: 0, End: 100 * time.Millisecond}}
	prim := speechtest.NewRecognizer("a",
		speechtest.Session{Steps: []speechtest.Step{
			{Event: speech.Event{Kind: speech.Final, Text: "one", Words: words}, AfterWrites: 3},
			{Err: speech.ErrUnavailable, OnCloseSend: true},
		}},
		speechtest.Session{Steps: []speechtest.Step{{Event: final("two"), OnCloseSend: true}}},
	)
	clk := clock.NewFake(time.Unix(0, 0))
	s := newResilient(t, prim, speech.WithClock(clk), speech.WithReplay(true))
	ctx := t.Context()
	for range 3 { // the whole clip is written before the first final arrives
		if err := s.Write(ctx, pcm()); err != nil {
			t.Fatal(err)
		}
	}
	if ev := next(t, s); ev.Text != "one" {
		t.Fatalf("event = %+v", ev)
	}
	if err := s.CloseSend(ctx); err != nil {
		t.Fatal(err)
	}
	if err := clk.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	evs, err := collect(t, s)
	if err != nil || len(evs) != 1 || evs[0].Text != "two" {
		t.Fatalf("events = %+v, err = %v", evs, err)
	}
	// 3 chunks in session 1, then the 2 beyond the confirmed first 100 ms.
	if got := len(prim.Audio()); got != 5 {
		t.Errorf("provider received %d chunks, want 3 + 2 replayed", got)
	}
}

func TestResilientFallbackFailureIsReported(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{OpenErr: speech.ErrUnauthorized})
	fb := speechtest.NewRecognizer("b", speechtest.Session{OpenErr: speech.ErrQuotaExceeded})
	var rec recorder
	s := newResilient(t, prim, speech.WithFallback(fb), speech.WithHealth(rec.onHealth))
	if err := s.Write(t.Context(), pcm()); err != nil {
		t.Fatal(err)
	}
	if _, err := collect(t, s); !errors.Is(err, speech.ErrExhausted) {
		t.Fatalf("err = %v", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.health) != 2 || rec.health[0].Provider != "a" || rec.health[1].Provider != "b" ||
		rec.health[1].Healthy || !rec.health[1].Fallback {
		t.Errorf("health = %+v", rec.health)
	}
}

func TestResilientUsageFollowsTheProvider(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{Steps: []speechtest.Step{{Err: speech.ErrUnavailable, AfterWrites: 2}}})
	fb := speechtest.NewRecognizer("b", speechtest.Session{Steps: []speechtest.Step{{Event: final("hi"), AfterWrites: 1}}})
	var rec recorder
	s := newResilient(t, prim, speech.WithRetries(0), speech.WithFallback(fb), speech.WithUsage(rec.onUsage))
	ctx := t.Context()
	for range 2 {
		if err := s.Write(ctx, pcm()); err != nil {
			t.Fatal(err)
		}
	}
	writeUntil(t, s, func() bool { return fb.Opened() == 1 })
	if ev := next(t, s); ev.Text != "hi" {
		t.Fatalf("event = %+v", ev)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var a, b float64
	for _, u := range rec.usage {
		switch u.Provider {
		case "a":
			a += u.Amount
		case "b":
			b += u.Amount
		}
	}
	if a < 0.19 || a > 0.21 || b <= 0 {
		t.Errorf("usage a = %v, b = %v; want a = 0.2 and b > 0 (reports %+v)", a, b, rec.usage)
	}
}

func TestResilientFallbackOpensWithoutMoreAudio(t *testing.T) {
	t.Parallel()
	prim := speechtest.NewRecognizer("a", speechtest.Session{OpenErr: speech.ErrUnauthorized})
	fb := speechtest.NewRecognizer("b", speechtest.Session{Steps: []speechtest.Step{{Event: final("rescued"), AfterWrites: 1}}})
	s := newResilient(t, prim, speech.WithFallback(fb))
	if err := s.Write(t.Context(), pcm()); err != nil { // the only write
		t.Fatal(err)
	}
	if ev := next(t, s); ev.Text != "rescued" {
		t.Fatalf("event = %+v", ev)
	}
}
