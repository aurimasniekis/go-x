package ratelimit_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// step is one call in a scripted scenario: advance the clock, then call.
type step struct {
	advance time.Duration
	key     string
	n       float64
	ok      bool
	retry   time.Duration
}

func TestBucketAllowN(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		rate  float64
		burst int
		opts  []ratelimit.Option
		steps []step
	}{
		{
			name: "burst then refill", rate: 1, burst: 3,
			steps: []step{
				{key: "a", n: 1, ok: true},
				{key: "a", n: 1, ok: true},
				{key: "a", n: 1, ok: true},
				{key: "a", n: 1, retry: time.Second},
				{advance: 500 * time.Millisecond, key: "a", n: 1, retry: 500 * time.Millisecond},
				{advance: 500 * time.Millisecond, key: "a", n: 1, ok: true},
				{key: "a", n: 1, retry: time.Second},
			},
		},
		{
			name: "keys are independent", rate: 1, burst: 1,
			steps: []step{
				{key: "a", n: 1, ok: true},
				{key: "a", n: 1, retry: time.Second},
				{key: "b", n: 1, ok: true},
				{key: "", n: 1, ok: true},
			},
		},
		{
			name: "fractional and multiple tokens", rate: 2, burst: 4,
			steps: []step{
				{key: "a", n: 2.5, ok: true},
				{key: "a", n: 2, retry: 250 * time.Millisecond},
				{key: "a", n: 1.5, ok: true},
				{key: "a", n: 4, retry: 2 * time.Second},
			},
		},
		{
			name: "refused request takes nothing", rate: 1, burst: 3,
			steps: []step{
				{key: "a", n: 2, ok: true},
				{key: "a", n: 2, retry: time.Second},
				{key: "a", n: 1, ok: true},
			},
		},
		{
			name: "zero and negative n are free", rate: 1, burst: 1,
			steps: []step{
				{key: "a", n: 1, ok: true},
				{key: "a", n: 0, ok: true},
				{key: "a", n: -5, ok: true},
				{key: "a", n: 1, retry: time.Second},
			},
		},
		{
			name: "impossible requests", rate: 1, burst: 2,
			steps: []step{
				{key: "a", n: 3, retry: ratelimit.Forever},
				{key: "a", n: math.NaN(), retry: ratelimit.Forever},
				{key: "a", n: math.Inf(1), retry: ratelimit.Forever},
				{key: "a", n: 2, ok: true},
			},
		},
		{
			name: "rate zero never refills", rate: 0, burst: 2,
			steps: []step{
				{key: "a", n: 1, ok: true},
				{key: "a", n: 1, ok: true},
				{advance: time.Hour, key: "a", n: 1, retry: ratelimit.Forever},
			},
		},
		{
			name: "refill is capped at burst", rate: 1, burst: 2,
			steps: []step{
				{key: "a", n: 2, ok: true},
				{advance: time.Hour, key: "a", n: 2, ok: true},
				{key: "a", n: 1, retry: time.Second},
			},
		},
		{
			name: "clock going backwards earns nothing", rate: 1, burst: 10,
			steps: []step{
				{key: "a", n: 10, ok: true},
				{advance: -time.Hour, key: "a", n: 1, retry: time.Second},
				{advance: time.Hour, key: "a", n: 10, retry: 10 * time.Second},
				{advance: time.Second, key: "a", n: 1, ok: true},
				{key: "a", n: 1, retry: time.Second},
			},
		},
		{
			name: "clock going backwards earns the ceiling nothing", rate: 100, burst: 100,
			opts: []ratelimit.Option{ratelimit.WithCeiling(1, 2)},
			steps: []step{
				{key: "a", n: 2, ok: true},
				{advance: -time.Hour, key: "b", n: 1, retry: time.Second},
				{advance: time.Hour, key: "b", n: 2, retry: 2 * time.Second},
				{advance: time.Second, key: "b", n: 1, ok: true},
				{key: "c", n: 1, retry: time.Second},
			},
		},
		{
			name: "ceiling limits all keys together", rate: 10, burst: 10,
			opts: []ratelimit.Option{ratelimit.WithCeiling(1, 2)},
			steps: []step{
				{key: "a", n: 1, ok: true},
				{key: "b", n: 1, ok: true},
				{key: "c", n: 1, retry: time.Second},
				{key: "a", n: 3, retry: ratelimit.Forever},
				{advance: time.Second, key: "c", n: 1, ok: true},
			},
		},
		{
			name: "per-key limit wins over a looser ceiling", rate: 1, burst: 1,
			opts: []ratelimit.Option{ratelimit.WithCeiling(100, 100)},
			steps: []step{
				{key: "a", n: 1, ok: true},
				{key: "a", n: 1, retry: time.Second},
				{key: "b", n: 1, ok: true},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newClock()
			b := ratelimit.NewBucket(tt.rate, tt.burst, append(tt.opts, ratelimit.WithClock(clk.Now))...)
			for i, s := range tt.steps {
				clk.Advance(s.advance)
				ok, retry := b.AllowN(s.key, s.n)
				if ok != s.ok || retry != s.retry {
					t.Fatalf("step %d: AllowN(%q, %v) = %v, %v; want %v, %v", i, s.key, s.n, ok, retry, s.ok, s.retry)
				}
			}
		})
	}
}

func TestBucketAllow(t *testing.T) {
	t.Parallel()
	clk := newClock()
	b := ratelimit.NewBucket(2, 1, ratelimit.WithClock(clk.Now))
	if ok, _ := b.Allow("k"); !ok {
		t.Fatal("first Allow refused")
	}
	if ok, retry := b.Allow("k"); ok || retry != 500*time.Millisecond {
		t.Fatalf("second Allow = %v, %v; want false, 500ms", ok, retry)
	}
}

func TestBucketReserve(t *testing.T) {
	t.Parallel()
	t.Run("refund returns the token", func(t *testing.T) {
		t.Parallel()
		b := ratelimit.NewBucket(0, 1, ratelimit.WithClock(newClock().Now))
		refund, _, ok := b.Reserve("k")
		if !ok {
			t.Fatal("Reserve refused")
		}
		if ok, retry := b.Allow("k"); ok || retry != ratelimit.Forever {
			t.Fatalf("Allow after Reserve = %v, %v; want false, Forever", ok, retry)
		}
		refund()
		if ok, _ := b.Allow("k"); !ok {
			t.Fatal("Allow after refund refused")
		}
	})
	t.Run("refund counts once and never exceeds burst", func(t *testing.T) {
		t.Parallel()
		b := ratelimit.NewBucket(0, 2, ratelimit.WithClock(newClock().Now))
		refund, _, _ := b.Reserve("k")
		refund()
		refund()
		for i := range 2 {
			if ok, _ := b.Allow("k"); !ok {
				t.Fatalf("Allow %d refused", i)
			}
		}
		if ok, _ := b.Allow("k"); ok {
			t.Fatal("third Allow allowed: refund exceeded the burst")
		}
	})
	t.Run("refused reservation", func(t *testing.T) {
		t.Parallel()
		b := ratelimit.NewBucket(1, 1, ratelimit.WithClock(newClock().Now))
		b.Allow("k")
		refund, retry, ok := b.Reserve("k")
		if ok || retry != time.Second {
			t.Fatalf("Reserve = %v, %v; want false, 1s", ok, retry)
		}
		refund()
		if ok, _ := b.Allow("k"); ok {
			t.Fatal("refund of a refused reservation gave a token")
		}
	})
	t.Run("refund also returns the ceiling token", func(t *testing.T) {
		t.Parallel()
		b := ratelimit.NewBucket(0, 5, ratelimit.WithCeiling(0, 1), ratelimit.WithClock(newClock().Now))
		refund, _, ok := b.Reserve("a")
		if !ok {
			t.Fatal("Reserve refused")
		}
		if ok, _ := b.Allow("b"); ok {
			t.Fatal("ceiling allowed a second request")
		}
		refund()
		if ok, _ := b.Allow("b"); !ok {
			t.Fatal("Allow after refund refused by the ceiling")
		}
	})
}

func TestBucketZeroValue(t *testing.T) {
	t.Parallel()
	var b ratelimit.Bucket
	if ok, retry := b.Allow("k"); ok || retry != ratelimit.Forever {
		t.Fatalf("zero Bucket Allow = %v, %v; want false, Forever", ok, retry)
	}
}

// TestBucketKeyFlood checks that a flood of new keys neither resets keys
// already tracked nor grows memory, and that new keys get in again once
// tracked keys have refilled.
func TestBucketKeyFlood(t *testing.T) {
	t.Parallel()
	clk := newClock()
	b := ratelimit.NewBucket(1, 2, ratelimit.WithMaxKeys(10), ratelimit.WithClock(clk.Now))
	b.AllowN("victim", 2)
	allowed := 0
	for i := range 1000 {
		if ok, _ := b.Allow(fmt.Sprintf("flood-%d", i)); ok {
			allowed++
		}
		if i%100 == 0 {
			clk.Advance(10 * time.Millisecond)
		}
	}
	// 9 slots are free for flood keys; then they share one overflow bucket
	// of burst 2 that refills by 1 token in the 1 s the flood lasts.
	if allowed > 9+2+1 {
		t.Fatalf("flood keys allowed %d times; want at most 12", allowed)
	}
	if ok, _ := b.Allow("victim"); ok {
		t.Fatal("victim was reset by the flood")
	}
	clk.Advance(time.Minute)
	for i := range 10 {
		if ok, _ := b.Allow(fmt.Sprintf("late-%d", i)); !ok {
			t.Fatalf("late key %d refused after every bucket refilled", i)
		}
	}
}

func TestBucketOverflowRefund(t *testing.T) {
	t.Parallel()
	b := ratelimit.NewBucket(0, 1, ratelimit.WithMaxKeys(1), ratelimit.WithClock(newClock().Now))
	b.Allow("tracked")
	refund, _, ok := b.Reserve("overflow-a")
	if !ok {
		t.Fatal("first overflow Reserve refused")
	}
	if ok, _ := b.Allow("overflow-b"); ok {
		t.Fatal("overflow keys do not share a bucket")
	}
	refund()
	if ok, _ := b.Allow("overflow-b"); !ok {
		t.Fatal("refund did not return the overflow token")
	}
}

func TestBucketPanics(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fn   func()
	}{
		{"negative rate", func() { ratelimit.NewBucket(-1, 1) }},
		{"NaN rate", func() { ratelimit.NewBucket(math.NaN(), 1) }},
		{"infinite rate", func() { ratelimit.NewBucket(math.Inf(1), 1) }},
		{"zero burst", func() { ratelimit.NewBucket(1, 0) }},
		{"bad ceiling", func() { ratelimit.WithCeiling(1, 0) }},
		{"zero max keys", func() { ratelimit.WithMaxKeys(0) }},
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
