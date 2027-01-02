package live_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/policy/live"
)

func TestNewOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		opts []live.Option
		ok   bool
	}{
		{name: "defaults", ok: true},
		{name: "short maximum age", opts: []live.Option{live.WithMaxAge(time.Nanosecond), live.WithRand(nil)}, ok: true},
		{name: "nil clock", opts: []live.Option{live.WithClock(nil)}},
		{name: "zero maximum age", opts: []live.Option{live.WithMaxAge(0)}},
		{name: "zero load timeout", opts: []live.Option{live.WithLoadTimeout(0)}},
		{name: "zero interval", opts: []live.Option{live.WithInterval(0)}},
		{name: "interval at the maximum age", opts: []live.Option{live.WithInterval(live.DefaultMaxAge)}},
		{name: "own backoff", opts: []live.Option{live.WithBackoff(backoff.Policy{Base: time.Second})}, ok: true},
		{name: "bad backoff", opts: []live.Option{live.WithBackoff(backoff.Policy{Base: -1})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := live.New((&source{}).load, tt.opts...)
			if tt.ok != (err == nil) || (!tt.ok && !errors.Is(err, live.ErrInvalidOption)) {
				t.Errorf("New() error = %v, want ok = %v", err, tt.ok)
			}
		})
	}

	if _, err := live.New[string](nil); !errors.Is(err, live.ErrInvalidOption) {
		t.Errorf("New(nil) error = %v, want ErrInvalidOption", err)
	}
}

func TestZeroValue(t *testing.T) {
	t.Parallel()

	var v live.Value[string]

	if got := v.MaxAge(); got != 0 {
		t.Errorf("MaxAge() = %v, want 0", got)
	}

	v.Kick()
	v.OnChange(func(live.Snapshot[string]) { t.Error("OnChange called") })

	if _, err := v.Get(); !errors.Is(err, live.ErrNotLoaded) {
		t.Errorf("Get() error = %v, want ErrNotLoaded", err)
	}

	if _, err := v.GetFresh(t.Context(), 0); !errors.Is(err, live.ErrNotLoaded) {
		t.Errorf("GetFresh() error = %v, want ErrNotLoaded", err)
	}

	if err := v.Run(t.Context()); !errors.Is(err, live.ErrInvalidOption) {
		t.Errorf("Run() error = %v, want ErrInvalidOption", err)
	}

	if s := v.Status(); s.Sequence != 0 || s.Fresh || !s.ConfirmedAt.IsZero() || s.LastError != nil {
		t.Errorf("Status() = %+v, want zero", s)
	}
}

// MaxAge is the age the value enforces: served exactly that long, and not a
// nanosecond longer. A stricter GetFresh does not change it.
func TestMaxAge(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		opts []live.Option
		want time.Duration
	}{
		{name: "default", want: live.DefaultMaxAge},
		{name: "shorter", opts: []live.Option{live.WithMaxAge(5 * time.Second)}, want: 5 * time.Second},
		{name: "longer", opts: []live.Option{live.WithMaxAge(time.Hour)}, want: time.Hour},
		{name: "last option wins", opts: []live.Option{live.WithMaxAge(time.Hour), live.WithMaxAge(time.Second)}, want: time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			v, _, fake := fakeValue(t, tt.opts...)

			read := make(chan time.Duration)
			go func() { read <- v.MaxAge() }()

			if _, err := v.GetFresh(t.Context(), 0); err != nil {
				t.Fatalf("GetFresh() error = %v", err)
			}

			if got := <-read; got != tt.want {
				t.Errorf("MaxAge() = %v, want %v", got, tt.want)
			}

			fake.Advance(v.MaxAge())

			if _, err := v.Get(); err != nil {
				t.Errorf("Get() at MaxAge error = %v, want nil", err)
			}

			fake.Advance(time.Nanosecond)

			if _, err := v.Get(); !errors.Is(err, live.ErrStale) {
				t.Errorf("Get() past MaxAge error = %v, want ErrStale", err)
			}

			if got := v.MaxAge(); got != tt.want {
				t.Errorf("MaxAge() of a stale value = %v, want %v", got, tt.want)
			}
		})
	}
}

// Get serves a value up to and including the default maximum age of one
// minute, and not a nanosecond longer.
func TestStaleBoundary(t *testing.T) {
	t.Parallel()

	src := &source{}
	src.set(1, "r1", "one")

	fake := clock.NewFake(epoch)
	v := newValue(t, src.load, live.WithClock(fake))

	got, err := v.Get()
	if !errors.Is(err, live.ErrNotLoaded) || got.Sequence != 0 {
		t.Fatalf("Get() before a load = %+v, %v; want ErrNotLoaded", got, err)
	}

	confirm(t, v)

	if live.DefaultMaxAge != time.Minute {
		t.Fatalf("DefaultMaxAge = %v, want 1m", live.DefaultMaxAge)
	}

	fake.Advance(time.Minute)
	wantValue(t, v, "one")

	if !v.Status().Fresh {
		t.Error("Status().Fresh = false at the maximum age")
	}

	fake.Advance(time.Nanosecond)

	got, err = v.Get()
	if !errors.Is(err, live.ErrStale) || got.Value != "" {
		t.Fatalf("Get() after the maximum age = %+v, %v; want ErrStale", got, err)
	}

	if v.Status().Fresh {
		t.Error("Status().Fresh = true past the maximum age")
	}
}

func TestClockSetBackwardsIsStale(t *testing.T) {
	t.Parallel()

	v, _, fake := fakeValue(t)
	fake.Set(epoch.Add(-time.Nanosecond))

	if _, err := v.Get(); !errors.Is(err, live.ErrStale) {
		t.Fatalf("Get() error = %v, want ErrStale", err)
	}

	// A new confirmation on the corrected clock serves it again.
	confirm(t, v)
	wantValue(t, v, "one")
}

// Once a snapshot is found too old it stays stale until it is confirmed,
// even if the clock moves back into range.
func TestStaleSticks(t *testing.T) {
	t.Parallel()

	observers := []struct {
		name    string
		observe func(*live.Value[string])
	}{
		{name: "Get", observe: func(v *live.Value[string]) { _, _ = v.Get() }},
		{name: "Status", observe: func(v *live.Value[string]) { _ = v.Status() }},
		{name: "failed load", observe: func(v *live.Value[string]) { _, _ = v.GetFresh(context.Background(), 0) }},
	}
	clocks := []struct {
		name string
		at   time.Time
	}{
		{name: "set back", at: epoch.Add(-time.Hour)},
		{name: "too old", at: epoch.Add(time.Hour)},
	}

	for _, o := range observers {
		for _, c := range clocks {
			t.Run(o.name+", "+c.name, func(t *testing.T) {
				t.Parallel()

				v, src, fake := fakeValue(t)
				src.fail(errors.New("down"))
				fake.Set(c.at)
				o.observe(v)
				fake.Set(epoch.Add(3 * time.Second))

				if got, err := v.Get(); !errors.Is(err, live.ErrStale) {
					t.Fatalf("Get() = %+v, %v; want ErrStale", got, err)
				}

				if v.Status().Fresh {
					t.Error("Status().Fresh = true")
				}

				// GetFresh must ask the source, not use the snapshot.
				if _, err := v.GetFresh(t.Context(), time.Minute); !errors.Is(err, live.ErrStale) {
					t.Errorf("GetFresh() error = %v, want ErrStale", err)
				}

				src.set(1, "r1", "one")
				confirm(t, v)
				wantValue(t, v, "one")
			})
		}
	}
}

// Missing a stricter age of one operation does not make the value stale.
func TestStricterAgeDoesNotStick(t *testing.T) {
	t.Parallel()

	v, src, fake := fakeValue(t)
	src.fail(errors.New("down"))
	fake.Advance(2 * time.Second)

	if _, err := v.GetFresh(t.Context(), time.Second); !errors.Is(err, live.ErrStale) {
		t.Fatalf("GetFresh() error = %v, want ErrStale", err)
	}

	wantValue(t, v, "one")
}

// The configured maximum age has the same exact boundary.
func TestConfiguredMaxAge(t *testing.T) {
	t.Parallel()

	v, _, fake := fakeValue(t, live.WithMaxAge(5*time.Second))

	fake.Advance(5 * time.Second)
	wantValue(t, v, "one")
	fake.Advance(time.Nanosecond)

	if _, err := v.Get(); !errors.Is(err, live.ErrStale) {
		t.Fatalf("Get() error = %v, want ErrStale", err)
	}
}

// A load that brings nothing newer, or fails, keeps the current value.
func TestLoadsThatDoNotReplace(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")

	tests := []struct {
		name     string
		answer   func(context.Context, uint64) (live.Snapshot[string], error)
		want     error
		confirms bool
	}{
		{name: "unchanged", answer: answer(0, "", "", live.ErrUnchanged), confirms: true},
		{name: "duplicate", answer: answer(5, "r5", "other", nil), confirms: true},
		{name: "wrapped unchanged", answer: answer(0, "", "", fmt.Errorf("query: %w", live.ErrUnchanged)), want: live.ErrUnchanged},
		{name: "joined unchanged", answer: answer(0, "", "", errors.Join(live.ErrUnchanged, boom)), want: boom},
		{name: "late", answer: answer(4, "r4", "old", nil), want: live.ErrSequenceRegressed},
		{name: "same sequence, other revision", answer: answer(5, "x", "other", nil), want: live.ErrRevisionConflict},
		{name: "sequence zero", answer: answer(0, "r0", "zero", nil), want: live.ErrInvalidSnapshot},
		{name: "error", answer: answer(6, "r6", "six", boom), want: boom},
		{name: "panic", answer: func(context.Context, uint64) (live.Snapshot[string], error) {
			panic("loader broke")
		}, want: live.ErrLoaderPanic},
		{name: "goexit", answer: func(context.Context, uint64) (live.Snapshot[string], error) {
			runtime.Goexit()

			return live.Snapshot[string]{}, nil
		}, want: live.ErrLoaderPanic},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			next := answer(5, "r5", "five", nil)
			loader := func(ctx context.Context, have uint64) (live.Snapshot[string], error) {
				return next(ctx, have)
			}

			fake := clock.NewFake(epoch)
			v := newValue(t, loader, live.WithClock(fake))
			confirm(t, v)

			fake.Advance(time.Second)
			next = tt.answer

			_, err := v.GetFresh(t.Context(), 0)
			if !errors.Is(err, tt.want) || (tt.want != nil && !errors.Is(err, live.ErrStale)) {
				t.Fatalf("GetFresh() error = %v, want %v", err, tt.want)
			}

			wantValue(t, v, "five")

			status := v.Status()
			wantAt, wantFailures := epoch, 1

			if tt.confirms {
				wantAt, wantFailures = epoch.Add(time.Second), 0
			}

			if !status.ConfirmedAt.Equal(wantAt) || status.Failures != wantFailures ||
				!errors.Is(status.LastError, tt.want) || status.Sequence != 5 || status.Revision != "r5" {
				t.Errorf("Status() = %+v, want confirmed at %v, %d failures, error %v",
					status, wantAt, wantFailures, tt.want)
			}
		})
	}
}

func answer(sequence uint64, revision, value string, err error) live.Loader[string] {
	return func(context.Context, uint64) (live.Snapshot[string], error) {
		return live.Snapshot[string]{Value: value, Revision: revision, Sequence: sequence}, err
	}
}

func TestLoaderIsToldTheSequence(t *testing.T) {
	t.Parallel()

	var have []uint64

	v := newValue(t, func(_ context.Context, n uint64) (live.Snapshot[string], error) {
		have = append(have, n)

		return live.Snapshot[string]{Sequence: 7}, nil
	})
	confirm(t, v)
	confirm(t, v)

	if len(have) != 2 || have[0] != 0 || have[1] != 7 {
		t.Errorf("have = %v, want [0 7]", have)
	}
}

func TestNeverLoaded(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")

	for _, tt := range []struct {
		name string
		err  error
		want error
	}{
		{name: "error", err: boom, want: boom},
		{name: "unchanged without a snapshot", err: live.ErrUnchanged, want: live.ErrInvalidSnapshot},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			v := newValue(t, answer(0, "", "", tt.err))

			_, err := v.GetFresh(t.Context(), 0)
			if !errors.Is(err, live.ErrNotLoaded) || !errors.Is(err, tt.want) {
				t.Errorf("GetFresh() error = %v, want ErrNotLoaded and %v", err, tt.want)
			}

			if _, err := v.Get(); !errors.Is(err, live.ErrNotLoaded) {
				t.Errorf("Get() error = %v, want ErrNotLoaded", err)
			}
		})
	}
}

// A source that went back, such as a restored database, is reported, its
// value goes stale, and a sequence above the old one recovers at once.
func TestSequenceRegression(t *testing.T) {
	t.Parallel()

	v, src, fake := fakeValue(t)
	src.set(9, "r9", "nine")
	confirm(t, v)

	src.set(3, "r3", "restored")

	for range 2 {
		fake.Advance(30 * time.Second)

		if _, err := v.GetFresh(t.Context(), 0); !errors.Is(err, live.ErrSequenceRegressed) {
			t.Fatalf("GetFresh() error = %v, want ErrSequenceRegressed", err)
		}

		wantValue(t, v, "nine")
	}

	if s := v.Status(); !errors.Is(s.LastError, live.ErrSequenceRegressed) || s.Failures != 2 || s.Sequence != 9 {
		t.Errorf("Status() = %+v", s)
	}

	fake.Advance(time.Nanosecond)

	if _, err := v.Get(); !errors.Is(err, live.ErrStale) {
		t.Fatalf("Get() error = %v, want ErrStale", err)
	}

	src.set(10, "r3", "restored")
	confirm(t, v)
	wantValue(t, v, "restored")

	if s := v.Status(); s.LastError != nil || s.Failures != 0 {
		t.Errorf("Status() after recovery = %+v", s)
	}
}

func TestGetFreshAge(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		maxAge time.Duration
		age    time.Duration
		loads  bool
	}{
		{name: "within the stricter age", maxAge: time.Second, age: time.Second},
		{name: "older than the stricter age", maxAge: time.Second, age: time.Second + 1, loads: true},
		{name: "zero always loads", maxAge: 0, age: 0, loads: true},
		{name: "looser age within the configured one", maxAge: time.Hour, age: time.Minute},
		{name: "looser age cannot extend the configured one", maxAge: time.Hour, age: time.Minute + 1, loads: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			v, src, fake := fakeValue(t)
			src.set(2, "r2", "two")
			fake.Advance(tt.age)

			got, err := v.GetFresh(t.Context(), tt.maxAge)
			if err != nil {
				t.Fatalf("GetFresh() error = %v", err)
			}

			want := "one"
			if tt.loads {
				want = "two"
			}

			if got.Value != want {
				t.Errorf("GetFresh() = %q, want %q", got.Value, want)
			}
		})
	}
}

func TestGetFreshRefuses(t *testing.T) {
	t.Parallel()

	v, src, fake := fakeValue(t)

	if _, err := v.GetFresh(t.Context(), -1); !errors.Is(err, live.ErrInvalidOption) {
		t.Errorf("GetFresh(-1) error = %v, want ErrInvalidOption", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := v.GetFresh(ctx, 0); !errors.Is(err, live.ErrStale) || !errors.Is(err, context.Canceled) {
		t.Errorf("GetFresh(canceled) error = %v, want ErrStale and context.Canceled", err)
	}

	if src.count() != 1 {
		t.Errorf("loads = %d, want 1", src.count())
	}

	// A stricter age is not met by the snapshot Get still serves.
	src.fail(errors.New("down"))
	fake.Advance(2 * time.Second)

	if _, err := v.GetFresh(t.Context(), time.Second); !errors.Is(err, live.ErrStale) {
		t.Errorf("GetFresh(1s) error = %v, want ErrStale", err)
	}

	wantValue(t, v, "one")
}

// The age counts from the start of the load, so a load that outlasts the
// maximum age does not produce a servable value.
func TestAgeCountsFromTheStartOfTheLoad(t *testing.T) {
	t.Parallel()

	fake := clock.NewFake(epoch)
	v := newValue(t, func(context.Context, uint64) (live.Snapshot[string], error) {
		fake.Advance(2 * time.Minute)

		return live.Snapshot[string]{Sequence: 1}, nil
	}, live.WithClock(fake), live.WithLoadTimeout(time.Hour))

	if _, err := v.GetFresh(t.Context(), 0); !errors.Is(err, live.ErrStale) {
		t.Fatalf("GetFresh() error = %v, want ErrStale", err)
	}
}
