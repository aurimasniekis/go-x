package sqlitedb

import (
	"context"
	"sync"
	"time"
)

// HealthState is the storage health level of a [Health] tracker.
type HealthState string

// Health states.
const (
	// HealthOK means storage accepts writes.
	HealthOK HealthState = "ok"
	// HealthDegraded means storage is impaired but may recover: the disk is
	// full, an I/O error happened, the writer is busy for too long or an
	// external condition was reported with [Health.Degrade].
	HealthDegraded HealthState = "degraded"
	// HealthFailed means storage is broken: repeated I/O errors or
	// corruption. It is sticky: only a new [Health] (a new process) clears it.
	HealthFailed HealthState = "failed"
)

// HealthStatus is a snapshot of storage health.
type HealthStatus struct {
	// State is the health level.
	State HealthState `json:"state"`
	// Reason says why the state is not [HealthOK]; empty when it is.
	Reason string `json:"reason,omitempty"`
	// Since is when State or Reason last changed.
	Since time.Time `json:"since"`
}

// Thresholds of [Health].
const (
	// BusyDegradeAfter is how long the writer may be continuously busy
	// before health degrades.
	BusyDegradeAfter = 30 * time.Second
	// IOFailThreshold is the number of consecutive I/O errors that move
	// health to [HealthFailed].
	IOFailThreshold = 3
)

type degradeCause int

const (
	causeNone degradeCause = iota
	causeBusy
	causeIO
	causeFull
	causeExternal
)

// Health tracks the outcome of storage operations so that a readiness check
// can read it. [IsFull] and [IsIO] errors degrade it; [IOFailThreshold]
// consecutive I/O errors or any [IsCorrupt] error fail it; busy errors
// ([IsBusy]) degrade it only when they last longer than [BusyDegradeAfter].
//
// Each degradation clears only through evidence for its own cause: busy and
// I/O states clear on the next successful observation (a committed write
// transaction), a state set with [Health.Degrade] clears through
// [Health.Recover], and "disk full" clears only when the space probe commits
// a write that allocates new pages, because a small or empty transaction
// proves nothing about free space. A failed state never clears.
//
// A Health is safe for concurrent use. The zero value is not usable: get one
// from [DB.Health] (fed by the DB's write transactions and maintenance
// calls) or [NewHealth].
type Health struct {
	mu        sync.Mutex
	now       func() time.Time
	status    HealthStatus
	cause     degradeCause
	busySince time.Time
	ioErrors  int
	// probe commits a page-allocating write; one runs at a time.
	probe   func(context.Context) error
	probing bool
}

// HealthOption configures [NewHealth].
type HealthOption func(*Health)

// WithHealthClock sets the clock behind [HealthStatus.Since] and the busy
// duration (default time.Now).
func WithHealthClock(now func() time.Time) HealthOption {
	return func(h *Health) {
		if now != nil {
			h.now = now
		}
	}
}

// WithSpaceProbe sets the function [Health.ProbeSpace] runs to find out
// whether the database can grow again: it must commit a write that allocates
// new pages and return its error. Without a probe, "disk full" never clears.
func WithSpaceProbe(probe func(ctx context.Context) error) HealthOption {
	return func(h *Health) { h.probe = probe }
}

// NewHealth returns a tracker in state [HealthOK]. A [DB] creates its own
// ([DB.Health]); use NewHealth to track storage the DB does not see, or in
// tests.
func NewHealth(opts ...HealthOption) *Health {
	h := &Health{now: time.Now}
	for _, o := range opts {
		if o != nil {
			o(h)
		}
	}
	h.status = HealthStatus{State: HealthOK, Since: h.now()}
	return h
}

// Status returns the current health.
func (h *Health) Status() HealthStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}

func (h *Health) set(state HealthState, cause degradeCause, reason string) {
	if h.status.State == HealthFailed && state != HealthFailed {
		return
	}
	h.cause = cause
	if h.status.State != state || h.status.Reason != reason {
		h.status = HealthStatus{State: state, Reason: reason, Since: h.now()}
	}
}

// Observe records the outcome of a storage operation: nil for success, or
// the error. Errors that are not busy, full, I/O or corruption errors are
// ignored.
func (h *Health) Observe(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	switch {
	case err == nil:
		h.busySince = time.Time{}
		h.ioErrors = 0
		if h.status.State == HealthDegraded && (h.cause == causeBusy || h.cause == causeIO) {
			h.set(HealthOK, causeNone, "")
		}
	case IsCorrupt(err):
		h.set(HealthFailed, causeNone, "database corruption detected")
	case IsFull(err):
		h.set(HealthDegraded, causeFull, "database disk full")
	case IsIO(err):
		h.ioErrors++
		if h.ioErrors >= IOFailThreshold {
			h.set(HealthFailed, causeIO, "repeated database I/O errors")
		} else if h.cause != causeFull && h.cause != causeExternal {
			h.set(HealthDegraded, causeIO, "database I/O error")
		}
	case IsBusy(err):
		if h.busySince.IsZero() {
			h.busySince = now
		} else if now.Sub(h.busySince) > BusyDegradeAfter && h.cause != causeFull && h.cause != causeExternal {
			h.set(HealthDegraded, causeBusy, "database writer busy for more than "+BusyDegradeAfter.String())
		}
	}
}

// Degrade marks storage degraded for an external reason, such as free space
// below a reserve. It has no effect on a failed tracker.
func (h *Health) Degrade(reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.set(HealthDegraded, causeExternal, reason)
}

// Recover clears a degraded state set by [Health.Degrade] with the same
// reason, once its condition no longer holds. It does nothing for any other
// state.
func (h *Health) Recover(reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.status.State == HealthDegraded && h.cause == causeExternal && h.status.Reason == reason {
		h.set(HealthOK, causeNone, "")
	}
}

// ProbeSpace runs the space probe when storage is degraded because the disk
// was full, and clears that state when the probe succeeds. At most one probe
// runs at a time; concurrent calls return at once. It does nothing in any
// other state or without a probe. Do not call it inside a transaction: the
// probe of a [DB] is a write transaction.
func (h *Health) ProbeSpace(ctx context.Context) {
	h.mu.Lock()
	if h.cause != causeFull || h.status.State != HealthDegraded || h.probe == nil || h.probing {
		h.mu.Unlock()
		return
	}
	h.probing = true
	probe := h.probe
	h.mu.Unlock()
	err := probe(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.probing = false
	if err == nil && h.cause == causeFull && h.status.State == HealthDegraded {
		h.set(HealthOK, causeNone, "")
	}
}

// AcceptsWrites reports whether new work may be accepted: true only in
// state [HealthOK]. While storage is degraded as full it first runs
// [Health.ProbeSpace], so writes resume once space returns. Call it from a
// health check or before granting new access, not inside a transaction.
func (h *Health) AcceptsWrites(ctx context.Context) bool {
	h.ProbeSpace(ctx)
	return h.Status().State == HealthOK
}
