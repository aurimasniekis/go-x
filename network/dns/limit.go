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

// take takes one token from the bucket. If there is none, it reports how long
// it takes until there is one.
func (l *limits) take() (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// last only moves forward: a clock set back earns nothing twice.
	if now := l.now(); now.After(l.last) {
		l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
		l.last = now
	}

	if l.tokens < 1 {
		seconds := min((1-l.tokens)/l.rate, time.Hour.Seconds())

		return time.Duration(seconds * float64(time.Second)), false
	}

	l.tokens--

	return 0, true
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
