package ical

import (
	"fmt"
	"sort"
	"time"

	"github.com/emersion/go-ical"
)

// scanStep is how far apart zone states are sampled when looking for
// transitions. Real zones never change twice within this span.
const scanStep = 5 * 24 * time.Hour

type zoneState struct {
	offset int
	dst    bool
	abbr   string
}

func stateAt(loc *time.Location, unix int64) zoneState {
	t := time.Unix(unix, 0).In(loc)
	abbr, off := t.Zone()
	return zoneState{offset: off, dst: t.IsDST(), abbr: abbr}
}

type transition struct {
	at       time.Time // the instant, UTC
	from, to zoneState
}

// transitions finds the zone changes in (from, to] by sampling and bisection.
func transitions(loc *time.Location, from, to time.Time) []transition {
	var out []transition
	t, end := from.Unix(), to.Unix()
	cur := stateAt(loc, t)
	for t < end {
		next := min(t+int64(scanStep/time.Second), end)
		if stateAt(loc, next) == cur {
			t = next
			continue
		}
		// First second in (t, next] whose state differs from cur.
		lo, hi := t, next
		for hi-lo > 1 {
			mid := lo + (hi-lo)/2
			if stateAt(loc, mid) == cur {
				lo = mid
			} else {
				hi = mid
			}
		}
		st := stateAt(loc, hi)
		out = append(out, transition{at: time.Unix(hi, 0).UTC(), from: cur, to: st})
		cur, t = st, hi
	}
	return out
}

// ruleKey identifies transitions that repeat as one yearly rule.
type ruleKey struct {
	to, from zoneState
	month    time.Month
	weekday  time.Weekday
	nth      int // 1..4, or -1 for the last
	secs     int // wall-clock seconds into the day
}

func offsetString(secs int) string {
	sign := '+'
	if secs < 0 {
		sign, secs = '-', -secs
	}
	if secs%60 != 0 {
		return fmt.Sprintf("%c%02d%02d%02d", sign, secs/3600, secs%3600/60, secs%60)
	}
	return fmt.Sprintf("%c%02d%02d", sign, secs/3600, secs%3600/60)
}

// observance builds a STANDARD or DAYLIGHT component.
func observance(dst bool, dtstart time.Time, from, to zoneState, rrule string) *ical.Component {
	name := ical.CompTimezoneStandard
	if dst {
		name = ical.CompTimezoneDaylight
	}
	c := ical.NewComponent(name)
	setRaw(c, ical.PropDateTimeStart, dtstart.Format(layoutFloating))
	setRaw(c, ical.PropTimezoneOffsetFrom, offsetString(from.offset))
	setRaw(c, ical.PropTimezoneOffsetTo, offsetString(to.offset))
	SetText(c.Props, ical.PropTimezoneName, to.abbr)
	if rrule != "" {
		setRaw(c, ical.PropRecurrenceRule, rrule)
	}
	return c
}

func setRaw(c *ical.Component, name, value string) {
	p := ical.NewProp(name)
	p.Value = value
	c.Props.Set(p)
}

// VTimezone generates the VTIMEZONE component for loc from Go's time zone
// database, covering the instants from from to to.
//
// The component has the zone's name as TZID, one observance (STANDARD or
// DAYLIGHT) for the state in effect at from, and one for every change in the
// range. Changes are found by sampling and bisecting the zone database, to the
// second. Changes that repeat in consecutive years on the same local time and
// the same nth (or last) weekday of a month, such as "last Sunday of March",
// are written as one observance with a yearly RRULE that ends (UNTIL, in UTC)
// at the last change in the range; the others get an observance of their own.
// A zone without changes yields a single observance.
//
// Choose from before the earliest event of the calendar object and to after
// the latest instance that a client might show. The result is valid input for
// a VCALENDAR; encode it with go-ical. It returns an error wrapping
// [ErrInvalidRange] for a nil loc or from after to. VTimezone is safe for
// concurrent use.
func VTimezone(loc *time.Location, from, to time.Time) (*ical.Component, error) {
	if loc == nil || from.After(to) {
		return nil, fmt.Errorf("%w: VTIMEZONE needs a zone and from <= to", ErrInvalidRange)
	}
	comp := ical.NewComponent(ical.CompTimezone)
	SetText(comp.Props, ical.PropTimezoneID, loc.String())

	first := stateAt(loc, from.Unix())
	local := func(t time.Time, st zoneState) time.Time { return t.UTC().Add(time.Duration(st.offset) * time.Second) }
	comp.Children = append(comp.Children, observance(first.dst, local(from.Truncate(time.Second), first), first, first, ""))

	trs := transitions(loc, from, to)
	keys := make([]ruleKey, len(trs))
	groups := map[ruleKey][]int{}
	var order []ruleKey
	for i, tr := range trs {
		w := local(tr.at, tr.from)
		dim := time.Date(w.Year(), w.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
		nth := (w.Day()-1)/7 + 1
		if w.Day()+7 > dim {
			nth = -1
		}
		k := ruleKey{
			to: tr.to, from: tr.from, month: w.Month(), weekday: w.Weekday(), nth: nth,
			secs: w.Hour()*3600 + w.Minute()*60 + w.Second(),
		}
		keys[i] = k
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], i)
	}

	type built struct {
		dtstart time.Time
		comp    *ical.Component
	}
	var obs []built
	for _, k := range order {
		idx := groups[k]
		for start := 0; start < len(idx); {
			// A run of consecutive years.
			end := start + 1
			for end < len(idx) && local(trs[idx[end]].at, k.from).Year() == local(trs[idx[end-1]].at, k.from).Year()+1 {
				end++
			}
			firstTr, lastTr := trs[idx[start]], trs[idx[end-1]]
			dt := local(firstTr.at, k.from)
			rrule := ""
			if end-start > 1 {
				rrule = fmt.Sprintf("FREQ=YEARLY;BYMONTH=%d;BYDAY=%s;UNTIL=%s", int(k.month), byDay(k), lastTr.at.Format(layoutUTC))
			}
			obs = append(obs, built{dt, observance(k.to.dst, dt, k.from, k.to, rrule)})
			start = end
		}
	}
	sort.SliceStable(obs, func(i, j int) bool { return obs[i].dtstart.Before(obs[j].dtstart) })
	for _, o := range obs {
		comp.Children = append(comp.Children, o.comp)
	}
	return comp, nil
}

func byDay(k ruleKey) string {
	codes := [...]string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}
	return fmt.Sprintf("%d%s", k.nth, codes[k.weekday])
}
