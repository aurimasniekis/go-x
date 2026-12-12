package ratelimit

import (
	"fmt"
	"sync"
	"time"
)

// Window is an in-memory fixed-window counter per key: each key may make
// limit requests per period, counted from its first request in the
// period. It is simpler to reason about than a [Bucket] (for example "5
// codes per 15 minutes") but lets a client spend a whole limit at the end
// of one window and again at the start of the next.
//
// Memory is bounded by [WithMaxKeys]: expired windows are swept, and when
// none can be dropped new keys share one overflow window. State lives only
// in this process.
//
// A Window is safe for concurrent use and must not be copied after first
// use. The zero Window refuses every request; create one with [NewWindow].
type Window struct {
	mu        sync.Mutex
	limit     int
	period    time.Duration
	clock     func() time.Time
	maxKeys   int
	keys      map[string]*window
	overflow  *window
	lastSweep time.Time
	swept     bool
}

type window struct {
	count int
	start time.Time
}

// NewWindow returns a fixed-window limiter allowing limit requests per
// period per key. Options: [WithClock], [WithMaxKeys].
//
// NewWindow panics if limit is less than 1 or period is not positive.
func NewWindow(limit int, period time.Duration, opts ...Option) *Window {
	if limit < 1 {
		panic(fmt.Sprintf("ratelimit: NewWindow: limit %d must be at least 1", limit))
	}
	if period <= 0 {
		panic(fmt.Sprintf("ratelimit: NewWindow: period %v must be positive", period))
	}
	c := newConfig(opts)
	return &Window{
		limit:   limit,
		period:  period,
		clock:   c.clock,
		maxKeys: c.maxKeys,
		keys:    make(map[string]*window),
	}
}

// Allow counts one request for key. It reports whether the request may
// proceed and, when it may not, how long until the key's window ends.
// A refused request is not counted.
func (w *Window) Allow(key string) (ok bool, retryAfter time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.limit < 1 {
		return false, Forever
	}
	now := w.clock()
	st, ok := w.keys[key]
	if !ok {
		if len(w.keys) >= w.maxKeys {
			w.sweep(now)
		}
		if len(w.keys) >= w.maxKeys {
			if w.overflow == nil {
				w.overflow = &window{start: now}
			}
			st = w.overflow
		} else {
			st = &window{start: now}
			w.keys[key] = st
		}
	}
	if w.expired(st, now) {
		*st = window{start: now}
	}
	if st.count >= w.limit {
		return false, st.start.Add(w.period).Sub(now)
	}
	st.count++
	return true, 0
}

func (w *Window) expired(st *window, now time.Time) bool {
	return !now.Before(st.start.Add(w.period))
}

// sweep drops expired windows.
func (w *Window) sweep(now time.Time) {
	if w.swept && now.Sub(w.lastSweep) < sweepInterval {
		return
	}
	w.swept, w.lastSweep = true, now
	for k, st := range w.keys {
		if w.expired(st, now) {
			delete(w.keys, k)
		}
	}
	if w.overflow != nil && w.expired(w.overflow, now) {
		w.overflow = nil
	}
}
