package ical

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/teambition/rrule-go"
)

// MaxIterations bounds the work of one expansion: the number of instances a
// rule may generate, counted from DTSTART, before the end of the range being
// expanded. A rule that needs more (such as FREQ=SECONDLY started years
// before the window) makes [Expand] and [SplitRecurrence] fail with
// [ErrTooManyInstances] instead of burning CPU, which keeps expanding
// user-supplied events safe.
const MaxIterations = 1 << 20

// ErrTooManyInstances is returned (wrapped) when expansion would generate more
// than [MaxIterations] instances.
var ErrTooManyInstances = errors.New("ical: too many instances to expand")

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
	if err := r.checkSetPos(); err != nil {
		return nil, err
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
func (r *rule) build(dtstart time.Time, count int, until ...time.Time) (*rrule.RRule, error) {
	opt, err := rrule.StrToROption(strings.Join(r.parts, ";"))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRule, err)
	}
	opt.Dtstart = dtstart
	opt.Count = count
	if len(until) > 0 {
		opt.Until = until[0]
	}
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

// checkSetPos rejects a BYSETPOS that can never select anything in a sub-day
// rule. The rule engine does not stop on such a rule (FREQ=MINUTELY;BYSETPOS=2
// has one instance per period, so position 2 never exists) and would step
// through periods until year 9999.
func (r *rule) checkSetPos() error {
	period, _ := r.freqUnit()
	if period == 0 {
		return nil
	}
	var pos []string
	size := 1 // instances per period at most
	for _, p := range r.parts {
		k, v, _ := strings.Cut(p, "=")
		n := len(strings.Split(v, ","))
		switch k {
		case "BYSETPOS":
			pos = strings.Split(v, ",")
		case "BYSECOND":
			if period >= time.Minute {
				size *= n
			}
		case "BYMINUTE":
			if period >= time.Hour {
				size *= n
			}
		}
	}
	for _, p := range pos {
		n, err := strconv.Atoi(p)
		if err != nil {
			continue // rejected by the rule parser
		}
		if n > size || -n > size {
			return fmt.Errorf("%w: %w: BYSETPOS=%d never matches in a rule with at most %d instance(s) per period", ErrInvalidRule, ErrTooManyInstances, n, size)
		}
	}
	return nil
}

// checkTimeOfDay rejects a sub-day rule whose time-of-day filters can never
// match the times the rule steps through, such as FREQ=HOURLY;INTERVAL=24;
// BYHOUR=3 started at midnight. The rule engine never yields for those and
// would step through periods until year 9999. The times of day the rule
// visits repeat within a day, so a scan of one day is enough.
func (r *rule) checkTimeOfDay(dtstart time.Time) error {
	unit, _ := r.freqUnit()
	period := r.subDay()
	if unit == 0 {
		return nil
	}
	var hours, minutes, seconds []int
	for _, p := range r.parts {
		k, v, _ := strings.Cut(p, "=")
		var dst *[]int
		switch k {
		case "BYHOUR":
			dst = &hours
		case "BYMINUTE":
			if unit < time.Hour { // an hourly rule expands BYMINUTE instead
				dst = &minutes
			}
		case "BYSECOND":
			if unit < time.Minute { // a minutely rule expands BYSECOND instead
				dst = &seconds
			}
		}
		if dst == nil {
			continue
		}
		for s := range strings.SplitSeq(v, ",") {
			if n, err := strconv.Atoi(s); err == nil {
				*dst = append(*dst, n)
			}
		}
	}
	if len(hours)+len(minutes)+len(seconds) == 0 {
		return nil
	}
	const day = 86400
	step := int64(period/time.Second) % day
	tod := int64(dtstart.Hour()*3600 + dtstart.Minute()*60 + dtstart.Second())
	for range day + 1 {
		ok := func(vals []int, n int64) bool { return len(vals) == 0 || slices.Contains(vals, int(n)) }
		if ok(hours, tod/3600) && ok(minutes, tod%3600/60) && ok(seconds, tod%60) {
			return nil
		}
		tod = (tod + step) % day
	}
	return fmt.Errorf("%w: %w: the time-of-day parts never match the times the rule steps through", ErrInvalidRule, ErrTooManyInstances)
}

// subDay returns the length of one period of a sub-day rule (FREQ=SECONDLY,
// MINUTELY or HOURLY, times INTERVAL), or 0 for other rules.
func (r *rule) subDay() time.Duration {
	unit, interval := r.freqUnit()
	return unit * time.Duration(interval)
}

// freqUnit returns the length of the frequency's unit (0 unless sub-day) and
// the INTERVAL.
func (r *rule) freqUnit() (time.Duration, int) {
	var unit time.Duration
	interval := 1
	for _, p := range r.parts {
		switch k, v, _ := strings.Cut(p, "="); k {
		case "FREQ":
			switch strings.ToUpper(v) {
			case "SECONDLY":
				unit = time.Second
			case "MINUTELY":
				unit = time.Minute
			case "HOURLY":
				unit = time.Hour
			}
		case "INTERVAL":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				interval = n
			}
		}
	}
	return unit, interval
}

// iterate calls visit with the wall-clock starts (UTC fields) of the series in
// order, DTSTART included, until visit returns false, the series ends or
// [MaxIterations] starts were generated. RFC 5545 makes DTSTART the first
// instance even when the rule would not generate it, and it counts towards
// COUNT.
func (r *rule) iterate(dtstart time.Time, visit func(time.Time) bool) error {
	if err := r.checkTimeOfDay(dtstart); err != nil {
		return err
	}
	period := r.subDay()
	probe, err := r.build(dtstart, r.count)
	if err != nil {
		return err
	}
	first, ok := probe.Iterator()()
	includeStart := !ok || !first.Equal(dtstart)
	count := r.count
	n := 0
	if includeStart {
		n++
		if !visit(dtstart) {
			return nil
		}
		if count > 0 {
			count--
			if count == 0 {
				return nil
			}
		}
	}
	// Sub-day rules get a synthetic UNTIL so the rule engine itself stops:
	// some rules never yield (FREQ=MINUTELY;BYSETPOS=2) and the engine would
	// step through periods forever.
	var limit time.Time
	capped := false
	if period > 0 {
		// Computed in seconds: the Duration would overflow for HOURLY.
		limit = time.Unix(dtstart.Unix()+4*MaxIterations*int64(period/time.Second), 0).UTC()
		capped = true
		if r.until.set && r.until.t.Add(48*time.Hour).Before(limit) {
			limit, capped = r.until.t.Add(48*time.Hour), false
		}
	}
	var rr *rrule.RRule
	if period > 0 {
		rr, err = r.build(dtstart, count, limit)
	} else {
		rr, err = r.build(dtstart, count)
	}
	if err != nil {
		return err
	}
	yielded := 0
	next := rr.Iterator()
	for {
		t, ok := next()
		if !ok {
			if capped && (count == 0 || yielded < count) {
				return fmt.Errorf("%w: more than %d periods since DTSTART", ErrTooManyInstances, 4*MaxIterations)
			}
			return nil
		}
		yielded++
		// Instances past UNTIL are not wanted (UNTIL may be UTC and the
		// fields are wall-clock, hence the padding).
		if r.until.set && !t.Equal(dtstart) && t.After(r.until.t.Add(48*time.Hour)) {
			return nil
		}
		if n++; n > MaxIterations {
			return fmt.Errorf("%w: more than %d instances before the end of the range", ErrTooManyInstances, MaxIterations)
		}
		if !visit(t) {
			return nil
		}
	}
}

// walls returns the wall-clock starts (UTC fields) of the series in [lo, hi],
// DTSTART included.
func (r *rule) walls(dtstart, lo, hi time.Time) ([]time.Time, error) {
	var out []time.Time
	err := r.iterate(dtstart, func(t time.Time) bool {
		if t.After(hi) {
			return false
		}
		if !t.Before(lo) {
			out = append(out, t)
		}
		return true
	})
	return out, err
}
