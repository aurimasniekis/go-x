package core

import (
	"encoding/json"
	"maps"
	"slices"
)

// View is a set of terminals kept current by applying events to a
// snapshot, following herdr-core's rules for each event type. Build one
// with NewView from Subscription.Snapshot and Apply every event from the
// same subscription.
//
// A View is not safe for concurrent use. The terminals it returns share
// their maps, slices and pointers with the view: copy before changing
// them.
type View struct {
	seq    uint64
	labels map[string]string
	terms  map[string]*Terminal
	order  []string
}

// NewView returns a view of snap. snap.Labels is the label filter: a
// terminal whose labels stop matching it leaves the view.
func NewView(snap Snapshot) *View {
	v := &View{labels: maps.Clone(snap.Labels)}
	v.reset(snap)
	return v
}

func (v *View) reset(snap Snapshot) {
	v.seq = snap.Seq
	v.terms = make(map[string]*Terminal, len(snap.Terminals))
	v.order = v.order[:0]
	for i := range snap.Terminals {
		v.put(snap.Terminals[i])
	}
}

func (v *View) put(t Terminal) {
	if _, ok := v.terms[t.Address]; !ok {
		v.order = append(v.order, t.Address)
	}
	v.terms[t.Address] = &t
}

func (v *View) drop(address string) {
	if _, ok := v.terms[address]; !ok {
		return
	}
	delete(v.terms, address)
	v.order = slices.DeleteFunc(v.order, func(a string) bool { return a == address })
}

// Seq returns the sequence number the view is current to.
func (v *View) Seq() uint64 { return v.seq }

// Len returns the number of terminals in the view.
func (v *View) Len() int { return len(v.order) }

// Terminals returns the terminals in the order they entered the view.
func (v *View) Terminals() []Terminal {
	out := make([]Terminal, 0, len(v.order))
	for _, a := range v.order {
		out = append(out, *v.terms[a])
	}
	return out
}

// Terminal returns the terminal at address, and false when the view does
// not hold it.
func (v *View) Terminal(address string) (Terminal, bool) {
	t, ok := v.terms[address]
	if !ok {
		return Terminal{}, false
	}
	return *t, true
}

// Apply applies one event and reports whether the view changed:
//
//   - missed replaces the view with its snapshot;
//   - an event whose Seq is not above the view's is dropped, as are
//     heartbeats and doc events (they change no terminal);
//   - created and restarted add or replace the record; removed drops it;
//   - lost keeps the terminal live, sets its end and clears its pid and
//     foreground; finished marks it finished, sets its end and clears its
//     foreground;
//   - status, turn, title, keep, size and foreground set their fields;
//   - labels replaces the labels, adds the record it may carry, and drops
//     a terminal that no longer matches the view's label filter.
//
// Events for terminals the view does not hold are ignored.
func (v *View) Apply(e Event) bool {
	switch e.Type {
	case EventMissed:
		if e.Missed == nil {
			return false
		}
		v.reset(*e.Missed)
		return true
	case EventHeartbeat:
		return false
	default:
	}
	if e.Seq <= v.seq {
		return false
	}
	v.seq = e.Seq
	switch e.Type {
	case EventCreated, EventRestarted:
		if e.Record == nil {
			return false
		}
		t := *e.Record
		if t.Address == "" {
			t.Address = e.Terminal
		}
		v.put(t)
		return true
	case EventRemoved:
		_, ok := v.terms[e.Terminal]
		v.drop(e.Terminal)
		return ok
	case EventLabels:
		return v.applyLabels(e)
	default:
	}
	t, ok := v.terms[e.Terminal]
	if !ok {
		return false
	}
	return applyTo(t, e)
}

func (v *View) applyLabels(e Event) bool {
	if e.Labels == nil {
		return false
	}
	t, ok := v.terms[e.Terminal]
	if !ok {
		if e.Record == nil {
			return false
		}
		rec := *e.Record
		if rec.Address == "" {
			rec.Address = e.Terminal
		}
		v.put(rec)
		t = v.terms[rec.Address]
	}
	t.Labels = e.Labels
	if !matchLabels(v.labels, t.Labels) {
		v.drop(t.Address)
	}
	return true
}

func matchLabels(filter, labels map[string]string) bool {
	for k, want := range filter {
		if got, ok := labels[k]; !ok || got != want {
			return false
		}
	}
	return true
}

// applyTo applies an event that changes fields of a held terminal.
func applyTo(t *Terminal, e Event) bool {
	switch e.Type {
	case EventLost, EventFinished:
		if e.End == nil {
			return false
		}
		if e.Type == EventLost {
			t.State = StateLive
			t.PID = nil
		} else {
			t.State = StateFinished
		}
		t.Reason, t.ExitCode, t.Signal, t.FinishedMS = e.End.Reason, e.End.ExitCode, e.End.Signal, e.End.FinishedMS
		t.Foreground = nil
	case EventKeep:
		if e.Keep == nil {
			return false
		}
		t.Keep = *e.Keep
	case EventStatus:
		if e.Status == nil {
			return false
		}
		t.Status, t.Records, t.Reported = e.Status.Status, e.Status.Records, e.Status.Reported
		// Older cores omit the timestamp: keep the last one then.
		if e.Status.StatusMS != nil || hasKey(e.Data, "status_ms") {
			t.StatusMS = e.Status.StatusMS
		}
	case EventTurn:
		if e.Turn == nil {
			return false
		}
		t.Turn = e.Turn.Turn
	case EventTitle:
		if e.Title == nil {
			return false
		}
		t.Title = *e.Title
	case EventSize:
		if e.Size == nil {
			return false
		}
		t.Cols, t.Rows = e.Size.Cols, e.Size.Rows
	case EventForeground:
		t.Foreground = e.Foreground
	default:
		return false
	}
	return true
}

func hasKey(data json.RawMessage, key string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(data, &m) != nil {
		return false
	}
	_, ok := m[key]
	return ok
}
