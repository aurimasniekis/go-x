package egress

import (
	"time"

	"github.com/aurimasniekis/go-x/policy/live"
)

const (
	// minRevalidate is the shortest interval the gateway honors, and the one
	// used when the age of the rules is not known.
	minRevalidate = time.Second
	// defaultRevalidate is the longest interval without [WithRevalidate].
	defaultRevalidate = time.Minute
)

// AgedSource is a [Source] that states its maximum age: how long after its last
// confirmation it still serves rules. A *live.Value is one; [Aged] makes one of
// another source. The Decider then asks the gateway to decide open flows again
// no later than when the rules go stale, instead of every second. It needs to
// know when the rules were last confirmed too, from a Status method like that of
// *live.Value.
type AgedSource interface {
	Source
	MaxAge() time.Duration
}

// confirmed is what a Source says about when it last confirmed its rules, as
// *live.Value does.
type confirmed interface{ Status() live.Status }

// Aged states the maximum age of a source that does not state its own, which has
// to be the one the source enforces, or gives an [AgedSource] such as a
// *live.Value a shorter one. Of maxAge and the age an AgedSource states itself,
// the shorter counts. The returned source passes on the Status method of the
// source, without which the age of its rules is not known.
//
// [New] refuses an age that is not positive, and so does a decision for such a
// source of [WithDomains]. A longer maxAge than a source that states no age
// enforces lets open flows run on stale rules for the difference. Aged returns
// nil for a nil source, also a nil pointer in the interface.
//
// An age never makes checks rarer than gateway.WithRevalidate.
func Aged(source Source, maxAge time.Duration) Source {
	if absent(source) {
		return nil
	}
	return aged{source, maxAge}
}

type aged struct {
	Source

	maxAge time.Duration
}

// MaxAge implements [AgedSource]: the shorter of the declared age and the one
// the source states.
func (a aged) MaxAge() time.Duration {
	if s, ok := a.Source.(AgedSource); ok {
		return min(a.maxAge, s.MaxAge())
	}
	return a.maxAge
}

// Status passes on what the source says; the zero Status if it says nothing.
func (a aged) Status() live.Status {
	if s, ok := a.Source.(confirmed); ok {
		return s.Status()
	}
	return live.Status{}
}

// freshness is until when the rules of a source may be used without another
// confirmation. The zero freshness is an unknown one.
type freshness struct {
	until  time.Time
	maxAge time.Duration
}

// freshnessOf is to be read before the rules are, so that it is never that of a
// later confirmation than theirs.
func freshnessOf(source Source) freshness {
	a, known := source.(AgedSource)
	s, says := source.(confirmed)
	if !known || !says || a.MaxAge() <= 0 {
		return freshness{}
	}
	at := s.Status().ConfirmedAt
	if at.IsZero() {
		return freshness{}
	}
	return freshness{until: at.Add(a.MaxAge()), maxAge: a.MaxAge()}
}

// left is how much longer the rules are good, never more than the maximum age.
func (f freshness) left(now time.Time) time.Duration {
	if f.maxAge <= 0 {
		return 0
	}
	return min(f.until.Sub(now), f.maxAge)
}

// revalidation is the interval for a flow that is allowed with these rules.
func (d *Decider) revalidation(rules current) time.Duration {
	now := d.clock.Now()
	left := min(rules.fresh[0].left(now), rules.fresh[1].left(now))
	return max(min(left, d.revalidate), minRevalidate)
}
