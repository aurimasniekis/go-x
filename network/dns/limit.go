package dns

import (
	"sync"
	"time"
)

// limits are the limits of one socket or listener.
type limits struct {
	now   func() time.Time
	rate  float64
	burst float64
	slots chan struct{}

	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func (s *Server) newLimits() *limits {
	return &limits{
		now:    s.now,
		rate:   s.rate,
		burst:  float64(s.burst),
		slots:  make(chan struct{}, s.concurrency),
		tokens: float64(s.burst),
		last:   s.now(),
	}
}

// take takes one token from the bucket, if there is one.
func (l *limits) take() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.tokens = min(l.burst, l.tokens+max(0, now.Sub(l.last).Seconds())*l.rate)
	l.last = now

	if l.tokens < 1 {
		return false
	}

	l.tokens--

	return true
}

func (l *limits) acquire() bool {
	select {
	case l.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (l *limits) release() { <-l.slots }
