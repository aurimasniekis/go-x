package cron

import (
	"errors"
	"fmt"
	"math/bits"
	"strings"
	"time"
)

// Sentinel errors returned (wrapped) by [Parse] and [Every]. Test with
// [errors.Is].
var (
	// ErrInvalidSpec reports a cron expression that cannot be parsed or can
	// never fire.
	ErrInvalidSpec = errors.New("cron: invalid spec")
	// ErrInvalidZone reports a time zone that is not an IANA zone name.
	ErrInvalidZone = errors.New("cron: invalid time zone")
	// ErrInvalidInterval reports an interval shorter than one second.
	ErrInvalidInterval = errors.New("cron: invalid interval")
)

// MinInterval is the shortest interval accepted by [Every].
const MinInterval = time.Second

// Schedule says when something runs. Build one with [Parse] or [Every]; the
// zero Schedule never fires.
//
// A Schedule is an immutable value and is safe for concurrent use.
type Schedule struct {
	spec     string
	loc      *time.Location
	fields   fields
	interval time.Duration
	anchor   time.Time
}

// loadZone resolves tz. The empty name means UTC. "Local" is rejected
// because it depends on the host.
func loadZone(tz string) (*time.Location, error) {
	if tz == "" {
		return time.UTC, nil
	}
	if tz == "Local" {
		return nil, fmt.Errorf("%w: %q depends on the host, use an IANA name", ErrInvalidZone, tz)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w", ErrInvalidZone, tz, err)
	}
	return loc, nil
}

// Parse reads a five-field cron expression (minute hour day-of-month month
// day-of-week) or one of the macros @yearly, @annually, @monthly, @weekly,
// @daily, @midnight and @hourly, and evaluates it in the IANA zone tz. An
// empty tz means UTC.
//
// Parse returns an error wrapping [ErrInvalidSpec] for a malformed
// expression, one that can never fire (such as "0 0 31 2 *"), a TZ= or
// CRON_TZ= prefix (pass the zone in tz), and @every or @reboot (use
// [Every]). It returns one wrapping [ErrInvalidZone] for an unknown zone
// or "Local".
func Parse(spec, tz string) (Schedule, error) {
	loc, err := loadZone(tz)
	if err != nil {
		return Schedule{}, err
	}
	spec = strings.TrimSpace(spec)
	expr := spec
	switch {
	case spec == "":
		return Schedule{}, fmt.Errorf("%w: empty expression", ErrInvalidSpec)
	case hasPrefixFold(spec, "TZ=") || hasPrefixFold(spec, "CRON_TZ="):
		return Schedule{}, fmt.Errorf("%w: %q: pass the zone as the tz argument, not in the expression", ErrInvalidSpec, spec)
	case hasPrefixFold(spec, "@every"):
		return Schedule{}, fmt.Errorf("%w: %q: use Every for fixed intervals", ErrInvalidSpec, spec)
	case hasPrefixFold(spec, "@reboot"):
		return Schedule{}, fmt.Errorf("%w: %q: there is no process start to run at, use Every for fixed intervals", ErrInvalidSpec, spec)
	case strings.HasPrefix(spec, "@"):
		m, ok := macro(strings.ToLower(spec))
		if !ok {
			return Schedule{}, fmt.Errorf("%w: unknown macro %q", ErrInvalidSpec, spec)
		}
		expr = m
	}
	f, err := parseFields(expr)
	if err != nil {
		return Schedule{}, fmt.Errorf("%q: %w", spec, err)
	}
	if _, ok := f.next(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)); !ok {
		return Schedule{}, fmt.Errorf("%w: %q never fires", ErrInvalidSpec, spec)
	}
	return Schedule{spec: spec, loc: loc, fields: f}, nil
}

// Every returns a Schedule that fires at anchor and every d after it:
// anchor+d, anchor+2d, and so on. Instants before anchor are not
// occurrences, so Next of an earlier time returns anchor. d counts elapsed
// time, so the occurrences do not move when the zone changes its offset.
// The zone only decides in which location the returned times are expressed;
// an empty tz means UTC.
//
// Every returns an error wrapping [ErrInvalidInterval] when d is shorter
// than [MinInterval], and one wrapping [ErrInvalidZone] for an unknown zone
// or "Local".
func Every(d time.Duration, anchor time.Time, tz string) (Schedule, error) {
	loc, err := loadZone(tz)
	if err != nil {
		return Schedule{}, err
	}
	if d < MinInterval {
		return Schedule{}, fmt.Errorf("%w: %v is shorter than %v", ErrInvalidInterval, d, MinInterval)
	}
	return Schedule{spec: "@every " + d.String(), loc: loc, interval: d, anchor: anchor}, nil
}

// String returns the expression the Schedule was built from ("@every 1h0m0s"
// for an interval). The zero Schedule returns "".
func (s Schedule) String() string { return s.spec }

// Location returns the zone the Schedule is evaluated in, or nil for the
// zero Schedule.
func (s Schedule) Location() *time.Location { return s.loc }

// Next returns the first occurrence strictly after t, expressed in the
// Schedule's zone. It returns the zero time when there is none, which is
// the case for the zero Schedule and for an interval whose next occurrence is beyond the
// representable time range.
func (s Schedule) Next(t time.Time) time.Time {
	switch {
	case s.loc == nil:
		return time.Time{}
	case s.interval > 0:
		return s.nextInterval(t)
	}
	return s.nextCron(t)
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func (s Schedule) nextInterval(t time.Time) time.Time {
	if t.Before(s.anchor) {
		return s.anchor.In(s.loc)
	}
	// elapsed = t-anchor as a 128-bit nanosecond count, so an anchor any
	// distance away works; only the remainder modulo the interval matters.
	sec := uint64(t.Unix() - s.anchor.Unix()) // t >= anchor, so sec >= 0
	nsec := int64(t.Nanosecond() - s.anchor.Nanosecond())
	if nsec < 0 {
		sec--
		nsec += int64(time.Second)
	}
	hi, lo := bits.Mul64(sec, uint64(time.Second))
	var carry uint64
	lo, carry = bits.Add64(lo, uint64(nsec), 0)
	hi += carry
	rem := time.Duration(bits.Rem64(hi, lo, uint64(s.interval)))
	return t.Add(s.interval - rem).In(s.loc)
}

func (s Schedule) nextCron(t time.Time) time.Time {
	w := wall(t.In(s.loc))
	for {
		n, ok := s.fields.next(w)
		if !ok {
			return time.Time{}
		}
		// A wall time that repeats resolves to its first occurrence, which
		// may not be after t when t is in the second pass: skip it.
		if inst := resolve(s.loc, n); inst.After(t) {
			return inst.In(s.loc)
		}
		w = n
	}
}

// Upcoming returns up to n occurrences after from, in order. It returns an
// empty slice when n is not positive, and fewer than n entries when the
// schedule runs out. Memory use is proportional to n.
func (s Schedule) Upcoming(from time.Time, n int) []time.Time {
	out := []time.Time{}
	t := from
	for range n {
		t = s.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t)
	}
	return out
}
