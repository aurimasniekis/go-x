package router

import (
	"fmt"
	"math"
	"sync"
	"time"
)

// TokenBucket is a [Limiter] that allows each candidate a steady rate of
// requests with a burst, using one bucket per candidate name. Buckets start
// full. It is safe for concurrent use.
type TokenBucket struct {
	rate  float64 // tokens per second
	burst float64

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewTokenBucket returns a limiter that lets each candidate start perSecond
// requests per second on average, and up to burst at once. perSecond must be
// positive and finite and burst at least 1; otherwise the error wraps
// [ErrInvalidOption]. For 600 requests per minute use (10, 10).
func NewTokenBucket(perSecond float64, burst int) (*TokenBucket, error) {
	if !(perSecond > 0) || math.IsInf(perSecond, 0) || burst < 1 {
		return nil, fmt.Errorf("%w: token bucket needs a positive rate and a burst of at least 1", ErrInvalidOption)
	}
	return &TokenBucket{rate: perSecond, burst: float64(burst), buckets: map[string]*bucket{}}, nil
}

// Allow implements [Limiter].
func (b *TokenBucket) Allow(candidate string, now time.Time) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bk := b.buckets[candidate]
	if bk == nil {
		bk = &bucket{tokens: b.burst, last: now}
		b.buckets[candidate] = bk
	}
	if el := now.Sub(bk.last); el > 0 {
		bk.tokens = min(b.burst, bk.tokens+el.Seconds()*b.rate)
		bk.last = now
	}
	if bk.tokens >= 1 {
		bk.tokens--
		return true, 0
	}
	return false, time.Duration((1 - bk.tokens) / b.rate * float64(time.Second))
}
