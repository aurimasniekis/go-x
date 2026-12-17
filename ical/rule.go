package ical

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/teambition/rrule-go"
)

// ErrInvalidRule is returned (wrapped) when an RRULE value cannot be parsed
// or combines COUNT and UNTIL.
var ErrInvalidRule = errors.New("ical: invalid recurrence rule")

// until is a parsed UNTIL value.
type until struct {
	set  bool
	date bool      // value form DATE
	utc  bool      // value form DATE-TIME with Z
	t    time.Time // fields in UTC
}

// rule is an RRULE value split into the parts this package manipulates.
type rule struct {
	parts []string // KEY=VALUE parts except COUNT and UNTIL
	count int
	until until
}

func parseRule(s string) (*rule, error) {
	s = strings.TrimSpace(s)
	if len(s) >= 6 && strings.EqualFold(s[:6], "RRULE:") {
		s = s[6:]
	}
	r := &rule{}
	hasFreq := false
	for p := range strings.SplitSeq(s, ";") {
		if p == "" {
			continue
		}
		k, v, ok := strings.Cut(p, "=")
		if !ok || v == "" {
			return nil, fmt.Errorf("%w: malformed part %q", ErrInvalidRule, p)
		}
		switch k = strings.ToUpper(k); k {
		case "COUNT":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("%w: COUNT %q", ErrInvalidRule, v)
			}
			r.count = n
		case "UNTIL":
			u, err := parseUntil(v)
			if err != nil {
				return nil, err
			}
			r.until = u
		default:
			if k == "FREQ" {
				hasFreq = true
			}
			r.parts = append(r.parts, k+"="+v)
		}
	}
	if !hasFreq {
		return nil, fmt.Errorf("%w: missing FREQ", ErrInvalidRule)
	}
	if r.count > 0 && r.until.set {
		return nil, fmt.Errorf("%w: COUNT and UNTIL are mutually exclusive", ErrInvalidRule)
	}
	// Validate the parts once, with a fixed start.
	if _, err := r.build(time.Unix(0, 0).UTC(), r.count); err != nil {
		return nil, err
	}
	return r, nil
}

func parseUntil(v string) (until, error) {
	switch len(v) {
	case len(layoutDate):
		t, err := time.Parse(layoutDate, v)
		if err == nil {
			return until{set: true, date: true, t: t}, nil
		}
	case len(layoutUTC):
		t, err := time.Parse(layoutUTC, strings.ToUpper(v))
		if err == nil {
			return until{set: true, utc: true, t: t.UTC()}, nil
		}
	case len(layoutFloating):
		t, err := time.Parse(layoutFloating, v)
		if err == nil {
			return until{set: true, t: t}, nil
		}
	}
	return until{}, fmt.Errorf("%w: UNTIL %q", ErrInvalidRule, v)
}

// build returns the rrule-go rule for the given wall-clock start (in UTC
// fields) and COUNT. UNTIL is not passed on: callers filter on it, because
// it can be a UTC instant while the rule runs on wall-clock fields.
func (r *rule) build(dtstart time.Time, count int) (*rrule.RRule, error) {
	opt, err := rrule.StrToROption(strings.Join(r.parts, ";"))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRule, err)
	}
	opt.Dtstart = dtstart
	opt.Count = count
	rr, err := rrule.NewRRule(*opt)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRule, err)
	}
	return rr, nil
}

// format renders the rule with the given COUNT and UNTIL value (either may be
// empty).
func (r *rule) format(count int, untilValue string) string {
	parts := append([]string(nil), r.parts...)
	if count > 0 {
		parts = append(parts, "COUNT="+strconv.Itoa(count))
	}
	if untilValue != "" {
		parts = append(parts, "UNTIL="+untilValue)
	}
	return strings.Join(parts, ";")
}

// walls returns the wall-clock starts (UTC fields) of the series in
// [lo, hi], DTSTART included. RFC 5545 makes DTSTART the first instance even
// when the rule would not generate it, and it counts towards COUNT.
func (r *rule) walls(dtstart, lo, hi time.Time) ([]time.Time, error) {
	probe, err := r.build(dtstart, r.count)
	if err != nil {
		return nil, err
	}
	first, ok := probe.Iterator()()
	includeStart := !ok || !first.Equal(dtstart)
	count := r.count
	var out []time.Time
	if includeStart {
		if !dtstart.Before(lo) && !dtstart.After(hi) {
			out = append(out, dtstart)
		}
		if count > 0 {
			count--
			if count == 0 {
				return out, nil
			}
		}
	}
	if lo.Before(dtstart) {
		lo = dtstart
	}
	if hi.Before(lo) {
		return out, nil
	}
	rr, err := r.build(dtstart, count)
	if err != nil {
		return nil, err
	}
	return append(out, rr.Between(lo, hi, true)...), nil
}
