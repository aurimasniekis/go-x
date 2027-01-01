package live_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/policy/live"
)

// source is a Loader whose answer the test sets.
type source struct {
	mu    sync.Mutex
	snap  live.Snapshot[string]
	err   error
	calls int
	at    []time.Time
}

func (s *source) set(sequence uint64, revision, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.snap = live.Snapshot[string]{Value: value, Revision: revision, Sequence: sequence}
	s.err = nil
}

func (s *source) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.err = err
}

func (s *source) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.calls
}

func (s *source) times() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]time.Time(nil), s.at...)
}

func (s *source) load(context.Context, uint64) (live.Snapshot[string], error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls++
	s.at = append(s.at, time.Now())

	return s.snap, s.err
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func newValue[T any](tb testing.TB, loader live.Loader[T], opts ...live.Option) *live.Value[T] {
	tb.Helper()

	v, err := live.New(loader, opts...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}

	return v
}

// fakeValue returns a loaded value on a fake clock, holding sequence 1.
func fakeValue(tb testing.TB, opts ...live.Option) (*live.Value[string], *source, *clock.Fake) {
	tb.Helper()

	src := &source{}
	src.set(1, "r1", "one")

	fake := clock.NewFake(epoch)
	v := newValue(tb, src.load, append([]live.Option{live.WithClock(fake)}, opts...)...)
	confirm(tb, v)

	return v, src, fake
}

func confirm(tb testing.TB, v *live.Value[string]) {
	tb.Helper()

	if _, err := v.GetFresh(tb.Context(), 0); err != nil {
		tb.Fatalf("GetFresh: %v", err)
	}
}

func wantValue(tb testing.TB, v *live.Value[string], want string) {
	tb.Helper()

	got, err := v.Get()
	if err != nil || got.Value != want {
		tb.Fatalf("Get() = %q, %v; want %q", got.Value, err, want)
	}
}
