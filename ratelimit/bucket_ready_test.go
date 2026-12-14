package ratelimit_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

func TestBucketReadyAt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		make func(c *fakeClock) *ratelimit.Bucket
		do   func(b *ratelimit.Bucket, c *fakeClock)
		key  string
		want time.Duration // from the clock's time after do
		ok   bool
	}{
		{
			name: "available now",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(1, 2, ratelimit.WithClock(c.Now)) },
			do:   func(*ratelimit.Bucket, *fakeClock) {}, key: "a", want: 0, ok: true,
		},
		{
			name: "after burst is spent",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(2, 1, ratelimit.WithClock(c.Now)) },
			do:   func(b *ratelimit.Bucket, _ *fakeClock) { b.Allow("a") }, key: "a", want: 500 * time.Millisecond, ok: true,
		},
		{
			name: "partly refilled",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(1, 1, ratelimit.WithClock(c.Now)) },
			do: func(b *ratelimit.Bucket, c *fakeClock) {
				b.Allow("a")
				c.Advance(400 * time.Millisecond)
			}, key: "a", want: 600 * time.Millisecond, ok: true,
		},
		{
			name: "other key unaffected",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(1, 1, ratelimit.WithClock(c.Now)) },
			do:   func(b *ratelimit.Bucket, _ *fakeClock) { b.Allow("a") }, key: "b", want: 0, ok: true,
		},
		{
			name: "ceiling is the limit",
			make: func(c *fakeClock) *ratelimit.Bucket {
				return ratelimit.NewBucket(10, 10, ratelimit.WithClock(c.Now), ratelimit.WithCeiling(1, 1))
			},
			do: func(b *ratelimit.Bucket, _ *fakeClock) { b.Allow("a") }, key: "b", want: time.Second, ok: true,
		},
		{
			name: "rate zero never refills",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(0, 1, ratelimit.WithClock(c.Now)) },
			do:   func(b *ratelimit.Bucket, _ *fakeClock) { b.Allow("a") }, key: "a", ok: false,
		},
		{
			name: "pause",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(1, 5, ratelimit.WithClock(c.Now)) },
			do:   func(b *ratelimit.Bucket, _ *fakeClock) { b.Pause("a", 30*time.Second) }, key: "a", want: 30 * time.Second, ok: true,
		},
		{
			name: "pause longer than refill",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(1, 1, ratelimit.WithClock(c.Now)) },
			do: func(b *ratelimit.Bucket, _ *fakeClock) {
				b.Allow("a")
				b.Pause("a", 10*time.Second)
			}, key: "a", want: 10 * time.Second, ok: true,
		},
		{
			name: "pause shorter than refill",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(0.1, 1, ratelimit.WithClock(c.Now)) },
			do: func(b *ratelimit.Bucket, _ *fakeClock) {
				b.Allow("a")
				b.Pause("a", time.Second)
			}, key: "a", want: 10 * time.Second, ok: true,
		},
		{
			name: "pause never shortens",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(1, 5, ratelimit.WithClock(c.Now)) },
			do: func(b *ratelimit.Bucket, _ *fakeClock) {
				b.Pause("a", time.Minute)
				b.Pause("a", time.Second)
				b.Pause("a", 0)
				b.Pause("a", -time.Hour)
			}, key: "a", want: time.Minute, ok: true,
		},
		{
			name: "pause ends",
			make: func(c *fakeClock) *ratelimit.Bucket { return ratelimit.NewBucket(1, 5, ratelimit.WithClock(c.Now)) },
			do: func(b *ratelimit.Bucket, c *fakeClock) {
				b.Pause("a", time.Minute)
				c.Advance(time.Minute)
			}, key: "a", want: 0, ok: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newClock()
			b := tt.make(c)
			tt.do(b, c)
			at, ok := b.ReadyAt(tt.key)
			if ok != tt.ok {
				t.Fatalf("ReadyAt ok = %v; want %v", ok, tt.ok)
			}
			if want := c.Now().Add(tt.want); ok && !at.Equal(want) {
				t.Fatalf("ReadyAt = %v; want %v", at, want)
			}
			if !ok && !at.IsZero() {
				t.Fatalf("ReadyAt = %v with ok false; want the zero time", at)
			}
		})
	}
}

func TestBucketReadyAtTakesNothing(t *testing.T) {
	t.Parallel()
	c := newClock()
	b := ratelimit.NewBucket(1, 1, ratelimit.WithClock(c.Now))
	for range 3 {
		if _, ok := b.ReadyAt("a"); !ok {
			t.Fatal("ReadyAt ok = false")
		}
	}
	if ok, _ := b.Allow("a"); !ok {
		t.Fatal("Allow after ReadyAt refused; ReadyAt must not take a token")
	}
}

func TestBucketPauseBlocksAllow(t *testing.T) {
	t.Parallel()
	c := newClock()
	b := ratelimit.NewBucket(1, 5, ratelimit.WithClock(c.Now))
	b.Pause("a", 10*time.Second)
	if ok, retry := b.Allow("a"); ok || retry != 10*time.Second {
		t.Fatalf("Allow while paused = %v, %v; want false, 10s", ok, retry)
	}
	if _, _, ok := b.Reserve("a"); ok {
		t.Fatal("Reserve while paused succeeded")
	}
	if ok, _ := b.Allow("b"); !ok {
		t.Fatal("pausing a must not block b")
	}
	c.Advance(4 * time.Second)
	if ok, retry := b.Allow("a"); ok || retry != 6*time.Second {
		t.Fatalf("Allow after 4s = %v, %v; want false, 6s", ok, retry)
	}
	c.Advance(6 * time.Second)
	if ok, _ := b.Allow("a"); !ok {
		t.Fatal("Allow after the pause refused")
	}
}

func TestBucketPauseSurvivesSweepAndOverflow(t *testing.T) {
	t.Parallel()
	c := newClock()
	b := ratelimit.NewBucket(1, 1, ratelimit.WithClock(c.Now), ratelimit.WithMaxKeys(1))
	b.Pause("a", time.Hour)
	// The map is full: a flood of new keys must neither drop the paused key
	// (even after its tokens are full) nor lose the pause.
	c.Advance(10 * time.Second)
	b.Allow("x")
	b.Allow("y")
	if ok, retry := b.Allow("a"); ok || retry != time.Hour-10*time.Second {
		t.Fatalf("Allow(a) = %v, %v; want paused for 59m50s", ok, retry)
	}
	// With the map full of a paused key, a new key's pause goes to the
	// shared overflow entry, which is swept only when unpaused and full.
	b.Pause("z", time.Minute)
	if ok, _ := b.Allow("w"); ok {
		t.Fatal("overflow entry should be paused for every overflowing key")
	}
	c.Advance(time.Minute)
	if ok, _ := b.Allow("w"); !ok {
		t.Fatal("overflow entry still paused after the pause ended")
	}
}

func TestZeroBucketReadyAtAndPause(t *testing.T) {
	t.Parallel()
	var b ratelimit.Bucket
	b.Pause("a", time.Second)
	if at, ok := b.ReadyAt("a"); ok || !at.IsZero() {
		t.Fatalf("zero Bucket ReadyAt = %v, %v; want zero, false", at, ok)
	}
}
