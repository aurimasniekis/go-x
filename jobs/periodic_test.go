package jobs_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/jobs"
)

func runPeriodic(t *testing.T, c *fakeClock, fn func(context.Context) error, opts ...jobs.PeriodicOption) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	opts = append(opts, jobs.PeriodicClock(c))
	go func() { done <- jobs.Periodic(ctx, "tick", time.Minute, fn, opts...) }()
	return func() {
		cancel()
		if err := recv(t, done); err != nil {
			t.Errorf("Periodic returned %v", err)
		}
	}
}

func TestPeriodicCallsEveryInterval(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	calls := make(chan struct{}, 8)
	stop := runPeriodic(t, c, func(context.Context) error { calls <- struct{}{}; return nil })
	defer stop()
	c.AwaitTimers(t, 1)
	select {
	case <-calls:
		t.Fatal("called before the first interval")
	default:
	}
	for range 3 {
		c.Advance(time.Minute)
		recv(t, calls)
		c.AwaitTimers(t, 1)
	}
}

func TestPeriodicRunImmediately(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	calls := make(chan struct{}, 8)
	stop := runPeriodic(t, c, func(context.Context) error { calls <- struct{}{}; return nil }, jobs.RunImmediately())
	defer stop()
	recv(t, calls)
}

func TestPeriodicSurvivesErrorsAndPanics(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	var (
		mu     sync.Mutex
		n      int
		errs   []error
		panics []any
	)
	calls := make(chan int, 8)
	fn := func(context.Context) error {
		mu.Lock()
		n++
		cur := n
		mu.Unlock()
		defer func() { calls <- cur }()
		switch cur {
		case 1:
			return errors.New("plain failure")
		case 2:
			panic("kaboom")
		}
		return nil
	}
	stop := runPeriodic(t, c, fn,
		jobs.OnError(func(name string, err error) {
			mu.Lock()
			defer mu.Unlock()
			if name != "tick" {
				t.Errorf("name = %q", name)
			}
			errs = append(errs, err)
		}),
		jobs.OnPanic(func(_ string, v any, stack []byte) {
			mu.Lock()
			defer mu.Unlock()
			if len(stack) == 0 {
				t.Error("empty stack")
			}
			panics = append(panics, v)
		}),
	)
	for want := 1; want <= 3; want++ {
		c.AwaitTimers(t, 1)
		c.Advance(time.Minute)
		if got := recv(t, calls); got != want {
			t.Fatalf("call %d, want %d", got, want)
		}
	}
	stop()
	mu.Lock()
	defer mu.Unlock()
	if len(errs) != 2 || !errors.Is(errs[1], jobs.ErrPanic) || len(panics) != 1 || panics[0] != "kaboom" {
		t.Errorf("errs = %v, panics = %v", errs, panics)
	}
}

func TestPeriodicSurvivesPanickingHooks(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	calls := make(chan int, 8)
	var n int
	fn := func(context.Context) error {
		n++
		defer func() { calls <- n }()
		if n == 1 {
			panic("first")
		}
		return errors.New("plain")
	}
	stop := runPeriodic(t, c, fn,
		jobs.OnError(func(string, error) { panic("onerror hook") }),
		jobs.OnPanic(func(string, any, []byte) { panic("onpanic hook") }),
	)
	for want := 1; want <= 3; want++ {
		c.AwaitTimers(t, 1)
		c.Advance(time.Minute)
		if got := recv(t, calls); got != want {
			t.Fatalf("call %d, want %d", got, want)
		}
	}
	stop()
}

func TestPeriodicInvalidArguments(t *testing.T) {
	t.Parallel()
	ok := func(context.Context) error { return nil }
	for name, tc := range map[string]struct {
		every time.Duration
		fn    func(context.Context) error
	}{
		"zero interval":     {0, ok},
		"negative interval": {-time.Second, ok},
		"nil function":      {time.Second, nil},
	} {
		if err := jobs.Periodic(t.Context(), "x", tc.every, tc.fn); !errors.Is(err, jobs.ErrInvalidInterval) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestPeriodicStopsWhenContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	err := jobs.Periodic(ctx, "x", time.Hour, func(context.Context) error { called = true; return nil }, jobs.RunImmediately())
	if err != nil || called {
		t.Errorf("err = %v, called = %v", err, called)
	}
}
