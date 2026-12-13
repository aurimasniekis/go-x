package transcript

import (
	"fmt"
	"iter"
	"time"
)

// Limit kinds reported by [LimitTracker] besides the rate-limit window
// names Claude Code writes (such as "five_hour").
const (
	// KindUsageLimit is a usage limit with no window name on the record.
	KindUsageLimit = "usage_limit"
	// KindWrapUp is the grace period in which Claude finishes its turn
	// after a limit was announced.
	KindWrapUp = "wrap_up"
)

const apiErrorUsageLimit = "usage_limit_reached"

const originAutoContinuation = "auto-continuation"

// Limit is a usage limit that is in effect.
type Limit struct {
	// Kind is the rate-limit window Claude Code named, [KindUsageLimit],
	// [KindWrapUp] or whatever [LimitTracker.Classify] returned.
	Kind string `json:"kind"`
	// ResetsAt is when the limit resets, or nil when unknown.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	// Since is the time of the record that set the limit, the zero time
	// when that record had no timestamp.
	Since time.Time `json:"since"`
}

// LimitTracker follows the usage-limit state of a session by being fed
// its records in order, typically through [LimitTracker.Scan].
//
// A limit is set by a usage-limit API error record or by whatever
// Classify recognizes, and replaced by a later one. A wrap-up marker sets
// the [KindWrapUp] limit unless a hard limit is already in effect, and
// keeps its reset time. A limit is cleared by an auto-continuation
// record, or by an assistant record with token usage after a hard limit
// was set, which shows the session works again; usage does not clear a
// wrap-up, because the wrap-up turn itself produces usage.
//
// The zero value is ready to use. A LimitTracker is not safe for
// concurrent use.
type LimitTracker struct {
	// NotBefore, when not zero, makes the tracker ignore records stamped
	// before it, so that limits recorded before a session was resumed do
	// not count. Records without a parseable timestamp are never
	// ignored.
	NotBefore time.Time
	// Classify is an optional hook to recognize limits that Claude Code
	// does not mark itself, for example a message from an API gateway.
	// It is called with every record that is not stale, before the
	// built-in rules; when it returns ok the record sets a limit of the
	// returned kind, with the reset time of the record if it has one.
	Classify func(Record) (kind string, ok bool)

	limit  Limit
	active bool
}

// Feed processes one record.
func (t *LimitTracker) Feed(r Record) {
	ts, hasTime := r.Time()
	if hasTime && !t.NotBefore.IsZero() && ts.Before(t.NotBefore) {
		return
	}
	set := func(kind string) {
		t.limit = Limit{Kind: kind, ResetsAt: cloneTime(r.ResetsAt), Since: ts}
		t.active = true
	}
	if t.Classify != nil {
		if kind, ok := t.Classify(r); ok {
			set(kind)
			return
		}
	}
	switch {
	case r.APIError == apiErrorUsageLimit:
		kind := r.RateLimitType
		if kind == "" {
			kind = KindUsageLimit
		}
		set(kind)
	case r.UsageLimitNote == KindWrapUp:
		if t.active && t.limit.Kind != KindWrapUp {
			return
		}
		prev := t.limit.ResetsAt
		set(KindWrapUp)
		if t.limit.ResetsAt == nil {
			t.limit.ResetsAt = prev
		}
	case r.Origin != nil && r.Origin.Kind == originAutoContinuation:
		t.active = false
	case t.active && t.limit.Kind != KindWrapUp && hasUsage(r):
		t.active = false
	}
}

// hasUsage reports whether r is a real assistant turn: an assistant
// record that is not an API error and used tokens.
func hasUsage(r Record) bool {
	m := r.Message
	return m != nil && m.Role == "assistant" && !r.IsAPIErrorMessage && r.APIError == "" &&
		m.Usage != nil && m.Usage.Total() > 0
}

// Scan feeds every record of recs to the tracker and returns the first
// error of recs.
func (t *LimitTracker) Scan(recs iter.Seq2[Record, error]) error {
	for r, err := range recs {
		if err != nil {
			return fmt.Errorf("transcript: scan limits: %w", err)
		}
		t.Feed(r)
	}
	return nil
}

// Limit returns the limit in effect, and false when there is none.
func (t *LimitTracker) Limit() (Limit, bool) {
	if !t.active {
		return Limit{}, false
	}
	return cloneLimit(t.limit), true
}

// LimitState is the persistable state of a [LimitTracker]: the limit in
// effect, if any. Store it next to the scanner offset ([Scanner.Offset])
// and give it back with [LimitTracker.Restore], so that a restarted
// process continues from that one offset without replaying records.
type LimitState struct {
	// Active is true when a limit is in effect; Limit is then valid.
	Active bool  `json:"active"`
	Limit  Limit `json:"limit"`
}

// State returns the current state of the tracker.
func (t *LimitTracker) State() LimitState {
	return LimitState{Active: t.active, Limit: cloneLimit(t.limit)}
}

// Restore replaces the state of the tracker, for example with one saved
// by [LimitTracker.State]. NotBefore and Classify are not part of the
// state and stay as they are.
func (t *LimitTracker) Restore(s LimitState) {
	t.active, t.limit = s.Active, cloneLimit(s.Limit)
	if !s.Active {
		t.limit = Limit{}
	}
}

func cloneTime(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneLimit(l Limit) Limit {
	l.ResetsAt = cloneTime(l.ResetsAt)
	return l
}
