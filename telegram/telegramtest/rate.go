package telegramtest

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
)

// Limits are the fake's rate limits. A zero field means its default.
type Limits struct {
	// ChatPerSecond and ChatBurst bound the sends to one private chat
	// (default 1 per second, burst 3).
	ChatPerSecond float64
	ChatBurst     int
	// GroupPerMinute bounds the sends to one group, supergroup or channel
	// (default 20 per minute, burst 20).
	GroupPerMinute int
	// GlobalPerSecond bounds all sends together (default 30 per second,
	// burst 30).
	GlobalPerSecond float64
	// Disabled turns rate limiting off.
	Disabled bool
}

func (l Limits) withDefaults() Limits {
	if l.ChatPerSecond <= 0 {
		l.ChatPerSecond = 1
	}
	if l.ChatBurst <= 0 {
		l.ChatBurst = 3
	}
	if l.GroupPerMinute <= 0 {
		l.GroupPerMinute = 20
	}
	if l.GlobalPerSecond <= 0 {
		l.GlobalPerSecond = 30
	}
	return l
}

// bucket is a token bucket refilled continuously at rate tokens per second
// up to capacity.
type bucket struct {
	rate, capacity, tokens float64
	last                   time.Time
}

func newBucket(rate, capacity float64, now time.Time) *bucket {
	return &bucket{rate: rate, capacity: capacity, tokens: capacity, last: now}
}

func (b *bucket) refill(now time.Time) {
	if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = math.Min(b.capacity, b.tokens+el*b.rate)
	}
	b.last = now
}

// wait is how long until one token is available; zero if one is.
func (b *bucket) wait() time.Duration {
	if b.tokens >= 1 {
		return 0
	}
	return time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
}

// rateLimitLocked takes one send from the global bucket and the chat's
// bucket, or answers 429 with retry_after (whole seconds, rounded up, at
// least 1) without taking anything.
func (s *Server) rateLimitLocked(chat telegram.Chat) *apiError {
	l := s.limits
	if l.Disabled {
		return nil
	}
	now := s.now()
	cb, ok := s.chatBuckets[chat.ID]
	if !ok {
		if chat.Type == chatPrivate {
			cb = newBucket(l.ChatPerSecond, float64(l.ChatBurst), now)
		} else {
			cb = newBucket(float64(l.GroupPerMinute)/60, float64(l.GroupPerMinute), now)
		}
		s.chatBuckets[chat.ID] = cb
	}
	cb.refill(now)
	s.globalBucket.refill(now)
	w := max(cb.wait(), s.globalBucket.wait())
	if w > 0 {
		secs := max(int(math.Ceil(w.Seconds())), 1)
		return &apiError{
			code:       http.StatusTooManyRequests,
			desc:       "Too Many Requests: retry after " + strconv.Itoa(secs),
			retryAfter: secs,
		}
	}
	cb.tokens--
	s.globalBucket.tokens--
	return nil
}
