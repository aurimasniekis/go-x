package sendqueue

import (
	"math"
	"time"
)

// readyEpsilon is the extra fraction of a token the queue waits for after a
// refill, so float rounding never lets it send a hair before Telegram's
// bucket has refilled. A bucket that already holds a whole token is ready.
const readyEpsilon = 1e-6

// bucket is a token bucket refilled continuously at rate tokens per second up
// to capacity. It is not safe for concurrent use; the queue's lock guards it.
type bucket struct {
	rate, capacity, tokens float64
	last                   time.Time
}

func newBucket(rate, capacity float64, now time.Time) *bucket {
	return &bucket{rate: rate, capacity: capacity, tokens: capacity, last: now}
}

func (b *bucket) level(now time.Time) float64 {
	t := b.tokens
	if el := now.Sub(b.last).Seconds(); el > 0 {
		t = math.Min(b.capacity, t+el*b.rate)
	}

	return t
}

// readyAt is when one token is available (now if one is). It does not change
// the bucket.
func (b *bucket) readyAt(now time.Time) time.Time {
	t := b.level(now)
	if t >= 1 {
		return now
	}

	// Waiting for a refill: wait a hair longer than the exact time.
	ns := math.Ceil((1 + readyEpsilon - t) / b.rate * float64(time.Second))

	return now.Add(time.Duration(ns))
}

// take refills to now and spends one token.
func (b *bucket) take(now time.Time) {
	b.tokens = b.level(now) - 1
	if now.After(b.last) {
		b.last = now
	}
}

// settle moves the bucket's clock to now without refilling: the send taken at
// dispatch counts as happening when its answer arrived. One send per chat is
// in flight at a time, so a chat's sends then conform to the bucket at the
// times Telegram saw them, however long each request took.
func (b *bucket) settle(now time.Time) {
	if now.After(b.last) {
		b.last = now
	}
}

func (b *bucket) full(now time.Time) bool { return b.level(now) >= b.capacity }

// set changes the rate and capacity, keeping the current level (clamped to
// the new capacity).
func (b *bucket) set(rate, capacity float64, now time.Time) {
	b.tokens = math.Min(capacity, b.level(now))
	if now.After(b.last) {
		b.last = now
	}

	b.rate, b.capacity = rate, capacity
}
