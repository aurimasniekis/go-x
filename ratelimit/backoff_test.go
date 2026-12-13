package ratelimit_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

func TestBackoffDelaySchedule(t *testing.T) {
	t.Parallel()
	b := ratelimit.NewBackoff(ratelimit.NewMemoryStore())
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{-1, 0},
		{0, 0},
		{1, 0},
		{2, 0},
		{3, 0},
		{4, time.Second},
		{5, 2 * time.Second},
		{6, 4 * time.Second},
		{7, 8 * time.Second},
		{8, 16 * time.Second},
		{12, 256 * time.Second},
		{13, 512 * time.Second},
		{14, 15 * time.Minute},
		{100, 15 * time.Minute},
		{1 << 30, 15 * time.Minute},
	}
	for _, tt := range tests {
		if got := b.Delay(tt.failures); got != tt.want {
			t.Errorf("Delay(%d) = %v; want %v", tt.failures, got, tt.want)
		}
	}
}

func TestBackoffDelayOptions(t *testing.T) {
	t.Parallel()
	b := ratelimit.NewBackoff(ratelimit.NewMemoryStore(),
		ratelimit.WithFree(0), ratelimit.WithBaseDelay(3*time.Second), ratelimit.WithMaxDelay(10*time.Second))
	want := []time.Duration{0, 3 * time.Second, 6 * time.Second, 10 * time.Second, 10 * time.Second}
	for f, w := range want {
		if got := b.Delay(f); got != w {
			t.Errorf("Delay(%d) = %v; want %v", f, got, w)
		}
	}
}

func TestBackoffBlocked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := newClock()
	b := ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithClock(clk.Now))
	check := func(step string, wantBlocked bool, wantRetry time.Duration, keys ...string) {
		t.Helper()
		blocked, retry, err := b.Blocked(ctx, keys...)
		if err != nil || blocked != wantBlocked || retry != wantRetry {
			t.Fatalf("%s: Blocked(%q) = %v, %v, %v; want %v, %v, nil", step, keys, blocked, retry, err, wantBlocked, wantRetry)
		}
	}
	fail := func(keys ...string) {
		t.Helper()
		if err := b.Fail(ctx, keys...); err != nil {
			t.Fatal(err)
		}
	}
	check("unknown key", false, 0, "acct")
	check("no keys", false, 0)
	for range 3 {
		fail("acct", "ip")
	}
	check("after the free failures", false, 0, "acct", "ip")
	fail("acct", "ip")
	check("fourth failure", true, time.Second, "acct")
	clk.Advance(400 * time.Millisecond)
	check("part way", true, 600*time.Millisecond, "acct")
	clk.Advance(600 * time.Millisecond)
	check("delay over", false, 0, "acct")
	fail("acct")
	check("fifth failure", true, 2*time.Second, "acct")
	check("longest wait of several keys", true, 2*time.Second, "ip", "acct", "other")
	check("ip only", false, 0, "ip")
	fail("acct", "acct")
	check("duplicate keys count once", true, 4*time.Second, "acct")
	if err := b.Reset(ctx, "acct"); err != nil {
		t.Fatal(err)
	}
	check("after reset", false, 0, "acct")
}

func TestBackoffDecay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t.Run("forgotten after the decay", func(t *testing.T) {
		t.Parallel()
		clk := newClock()
		b := ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithClock(clk.Now), ratelimit.WithDecay(time.Hour))
		for range 4 {
			_ = b.Fail(ctx, "k")
		}
		clk.Advance(time.Hour)
		_ = b.Fail(ctx, "k") // first failure of a fresh count
		if blocked, _, _ := b.Blocked(ctx, "k"); blocked {
			t.Fatal("failures before the decay still counted")
		}
	})
	t.Run("not forgotten while blocked", func(t *testing.T) {
		t.Parallel()
		clk := newClock()
		b := ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithClock(clk.Now),
			ratelimit.WithFree(0), ratelimit.WithBaseDelay(time.Hour), ratelimit.WithMaxDelay(time.Hour),
			ratelimit.WithDecay(time.Minute))
		_ = b.Fail(ctx, "k")
		clk.Advance(30 * time.Minute)
		if blocked, retry, _ := b.Blocked(ctx, "k"); !blocked || retry != 30*time.Minute {
			t.Fatalf("Blocked = %v, %v; want true, 30m", blocked, retry)
		}
		_ = b.Fail(ctx, "k")
		if got := b.Delay(2); got != time.Hour {
			t.Fatalf("Delay(2) = %v", got)
		}
	})
	t.Run("clock going backwards never extends the delay", func(t *testing.T) {
		t.Parallel()
		clk := newClock()
		b := ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithClock(clk.Now), ratelimit.WithFree(0))
		_ = b.Fail(ctx, "k")
		clk.Advance(-time.Hour)
		if blocked, retry, _ := b.Blocked(ctx, "k"); !blocked || retry != time.Second {
			t.Fatalf("Blocked = %v, %v; want true, 1s", blocked, retry)
		}
	})
}

// failingStore fails every call with errStore.
type failingStore struct{}

var errStore = errors.New("store down for key secret-user")

func (failingStore) Get(context.Context, string) (ratelimit.BackoffState, bool, error) {
	return ratelimit.BackoffState{}, false, errStore
}

func (failingStore) Update(context.Context, string, ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	return ratelimit.BackoffState{}, errStore
}

func (failingStore) Reset(context.Context, string) error { return errStore }

// writeFailingStore is a MemoryStore whose writes fail for the keys in bad
// (every key when bad is empty).
type writeFailingStore struct {
	ratelimit.MemoryStore
	bad string
}

func (s *writeFailingStore) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	if s.bad == "" || key == s.bad {
		return ratelimit.BackoffState{}, errStore
	}
	return s.MemoryStore.Update(ctx, key, u)
}

func (s *writeFailingStore) Reset(ctx context.Context, key string) error {
	if s.bad == "" || key == s.bad {
		return errStore
	}
	return s.MemoryStore.Reset(ctx, key)
}

func TestBackoffErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := ratelimit.NewBackoff(failingStore{})
	blocked, _, err := b.Blocked(ctx, "alice")
	if !blocked || !errors.Is(err, errStore) {
		t.Fatalf("Blocked = %v, %v; want true (fail closed) and the store error", blocked, err)
	}
	for name, err := range map[string]error{
		"Fail":         b.Fail(ctx, "alice", "bob"),
		"Fail (write)": ratelimit.NewBackoff(&writeFailingStore{}).Fail(ctx, "alice"),
		"Reset":        b.Reset(ctx, "alice", "bob"),
	} {
		if !errors.Is(err, errStore) {
			t.Errorf("%s = %v; want the store error", name, err)
		}
		if strings.Contains(strings.ReplaceAll(err.Error(), errStore.Error(), ""), "alice") {
			t.Errorf("%s error %q contains the key", name, err)
		}
	}
	if err := b.Fail(ctx, "alice", "bob"); strings.Count(err.Error(), "store down") != 2 {
		t.Errorf("Fail did not try every key: %v", err)
	}
}

func TestBackoffZeroValue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var b ratelimit.Backoff
	if blocked, _, err := b.Blocked(ctx, "k"); !blocked || !errors.Is(err, ratelimit.ErrNoStore) {
		t.Errorf("Blocked = %v, %v; want true, ErrNoStore", blocked, err)
	}
	if err := b.Fail(ctx, "k"); !errors.Is(err, ratelimit.ErrNoStore) {
		t.Errorf("Fail = %v; want ErrNoStore", err)
	}
	if err := b.Reset(ctx, "k"); !errors.Is(err, ratelimit.ErrNoStore) {
		t.Errorf("Reset = %v; want ErrNoStore", err)
	}
	a, err := b.Attempt(ctx, "k")
	if a == nil || a.Allowed || !errors.Is(err, ratelimit.ErrNoStore) {
		t.Errorf("Attempt = %+v, %v; want a refused attempt and ErrNoStore", a, err)
	}
}

// updateCounter counts the Update calls a Backoff makes.
type updateCounter struct {
	ratelimit.MemoryStore
	updates atomic.Int64
}

func (s *updateCounter) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	s.updates.Add(1)
	return s.MemoryStore.Update(ctx, key, u)
}

// TestBackoffNoKeys guards against failing open: a key list that ends up
// empty must refuse, not let every credential check through.
func TestBackoffNoKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tests := []struct {
		name string
		keys []string
	}{
		{name: "no keys"},
		{name: "empty slice", keys: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &updateCounter{}
			b := ratelimit.NewBackoff(store, ratelimit.WithFree(0))

			a, err := b.Attempt(ctx, tt.keys...)
			if !errors.Is(err, ratelimit.ErrNoKeys) {
				t.Fatalf("Attempt = %v; want ErrNoKeys", err)
			}
			if a == nil || a.Allowed {
				t.Fatalf("Attempt = %+v; want a refused attempt", a)
			}
			if err := a.Fail(ctx); err != nil {
				t.Errorf("Fail on a refused attempt = %v; want nil", err)
			}
			if err := a.Succeed(ctx); err != nil {
				t.Errorf("Succeed on a refused attempt = %v; want nil", err)
			}

			if n := store.updates.Load(); n != 0 {
				t.Errorf("store was written %d times; want none", n)
			}
		})
	}
}

func TestBackoffCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b := ratelimit.NewBackoff(ratelimit.NewMemoryStore())
	if err := b.Fail(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Fail = %v; want context.Canceled", err)
	}
}

func TestBackoffConcurrentFailures(t *testing.T) {
	t.Parallel()
	store := ratelimit.NewMemoryStore()
	b := ratelimit.NewBackoff(store)
	const n = 50
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { _ = b.Fail(t.Context(), "k") })
	}
	wg.Wait()
	if st, _, _ := store.Get(t.Context(), "k"); st.Failures != n {
		t.Fatalf("Failures = %d; want %d (no lost updates)", st.Failures, n)
	}
}

func TestBackoffPanics(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fn   func()
	}{
		{"nil store", func() { ratelimit.NewBackoff(nil) }},
		{"max below base", func() {
			ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithBaseDelay(time.Minute), ratelimit.WithMaxDelay(time.Second))
		}},
		{"negative free", func() { ratelimit.WithFree(-1) }},
		{"zero base delay", func() { ratelimit.WithBaseDelay(0) }},
		{"zero max delay", func() { ratelimit.WithMaxDelay(0) }},
		{"zero decay", func() { ratelimit.WithDecay(0) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("did not panic")
				}
			}()
			tt.fn()
		})
	}
}

func TestNilOptions(t *testing.T) {
	t.Parallel()
	b := ratelimit.NewBucket(1, 1, nil, ratelimit.WithClock(nil))
	if ok, _ := b.Allow("k"); !ok {
		t.Fatal("Allow refused")
	}
}
