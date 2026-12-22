package session

import (
	"slices"
	"sync"
	"sync/atomic"
)

// Revocation names what a commit revoked, for [Revocations.Notify]. A
// watch is signaled when any set field matches it; an empty Revocation
// matches nothing but still advances the generation.
type Revocation struct {
	// All matches every watch, such as after a change of grants.
	All bool
	// UserID matches the watches of that user's sessions.
	UserID string
	// SessionID matches the watch of that session.
	SessionID string
	// Scope matches the watches whose scopes include it (see
	// [Session.Scope]).
	Scope string
}

// WatchTarget says which revocations a [StreamWatch] cares about.
type WatchTarget struct {
	// UserID is the user of the stream's session.
	UserID string
	// SessionID is the stream's session.
	SessionID string
	// Scopes are the revocation scopes the stream depends on.
	Scopes []string
}

// Revocations tells open streams (server-sent events, WebSockets) that
// a session they depend on may have been revoked, so that they check
// again at once instead of at the next periodic check. Share one with
// [WithRevocations] and with the code that serves streams.
//
// Signals carry no data and never block the revoker: each watch holds
// at most one pending signal, so a burst of revocations makes the
// stream check once. A signal never means "revoked" by itself; the
// stream validates the session ([Manager.Validate]) when it fires.
//
// The zero value is empty and ready to use. A Revocations is safe for
// concurrent use and must not be copied after first use.
type Revocations struct {
	mu      sync.Mutex
	watches map[*StreamWatch]struct{}
	// gen counts notifications. A session remembers the value it was
	// authenticated under, so that a revocation committed between
	// authentication and Watch is not missed.
	gen atomic.Uint64
}

// NewRevocations returns an empty Revocations.
func NewRevocations() *Revocations { return &Revocations{} }

// Generation returns how many notifications there have been. It is safe
// to call on a nil *Revocations and then returns 0.
func (r *Revocations) Generation() uint64 {
	if r == nil {
		return 0
	}
	return r.gen.Load()
}

// Active returns the number of open watches, for metrics and tests.
func (r *Revocations) Active() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.watches)
}

// Notify advances the generation and signals every watch rev matches.
// It does not block, however many watches there are. Call it after the
// transaction that revoked has committed; the manager does so itself
// when configured with [WithRevocations].
func (r *Revocations) Notify(rev Revocation) {
	r.gen.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	for w := range r.watches {
		if w.matches(rev) {
			w.signal()
		}
	}
}

// Watch registers a stream and returns its watch; Close it when the
// stream ends. gen is the [Revocations.Generation] read before the
// stream's session was validated (a [Session] returned by the manager
// carries it, see [Manager.Watch]): when something was revoked since
// then, the watch is signaled at once.
func (r *Revocations) Watch(t WatchTarget, gen uint64) *StreamWatch {
	c := make(chan struct{}, 1)
	w := &StreamWatch{C: c, c: c, r: r, t: t}
	w.t.Scopes = slices.Clone(t.Scopes)
	r.mu.Lock()
	if r.watches == nil {
		r.watches = map[*StreamWatch]struct{}{}
	}
	r.watches[w] = struct{}{}
	r.mu.Unlock()
	if r.gen.Load() != gen {
		w.signal()
	}
	return w
}

// StreamWatch receives on C whenever a revocation may affect its
// stream. Create it with [Revocations.Watch] or [Manager.Watch]. It is
// safe for concurrent use.
type StreamWatch struct {
	// C receives a value when a matching revocation was notified since
	// the last receive. It is never closed.
	C    <-chan struct{}
	c    chan struct{}
	r    *Revocations
	t    WatchTarget
	once sync.Once
}

// Close unregisters the watch. It is safe to call more than once and on
// the inert watch [Manager.Watch] returns without revocations.
func (w *StreamWatch) Close() {
	if w.r == nil {
		return
	}
	w.once.Do(func() {
		w.r.mu.Lock()
		delete(w.r.watches, w)
		w.r.mu.Unlock()
	})
}

// signal queues one pending signal unless one is already queued.
func (w *StreamWatch) signal() {
	select {
	case w.c <- struct{}{}:
	default: // a check is already pending
	}
}

// matches reports whether rev may affect the watch.
func (w *StreamWatch) matches(rev Revocation) bool {
	switch {
	case rev.All:
		return true
	case rev.SessionID != "" && w.t.SessionID == rev.SessionID:
		return true
	case rev.UserID != "" && w.t.UserID == rev.UserID:
		return true
	case rev.Scope != "" && slices.Contains(w.t.Scopes, rev.Scope):
		return true
	}
	return false
}

// inertWatch returns a watch that is never signaled.
func inertWatch() *StreamWatch {
	c := make(chan struct{})
	return &StreamWatch{C: c, c: c}
}

// Watch registers a stream that depends on s, which must come from
// [Manager.Authenticate], [Manager.Validate], [Manager.ValidateID],
// [Manager.Reauthenticate] or [Manager.Rotate]. The
// watch fires when s, its user's sessions or its scope are revoked
// through this manager, or when anything was notified since s was
// authenticated. Without [WithRevocations] it returns a watch that
// never fires; Close it either way.
func (m *Manager) Watch(s Session) *StreamWatch {
	if m.revs == nil {
		return inertWatch()
	}
	t := WatchTarget{UserID: s.UserID, SessionID: s.ID}
	if s.Scope != "" {
		t.Scopes = []string{s.Scope}
	}
	return m.revs.Watch(t, s.gen)
}

// notify tells the revocations, if any, that rev happened.
func (m *Manager) notify(rev Revocation) {
	if m.revs != nil {
		m.revs.Notify(rev)
	}
}
