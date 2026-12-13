package coretest

import (
	"maps"

	"github.com/aurimasniekis/go-x/herdr/core"
)

// subscription is an events.subscribe filter.
type subscription struct {
	terminal   string // address
	childrenOf string // address
	labels     map[string]string
	docsOnly   bool
}

// matches reports whether the subscription hears a terminal with these
// labels.
func (s *subscription) matches(t *core.Terminal, labels map[string]string) bool {
	switch {
	case s.docsOnly:
		return false
	case s.terminal != "" && t.Address != s.terminal:
		return false
	case s.childrenOf != "" && t.Parent != s.childrenOf:
		return false
	}
	for k, v := range s.labels {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// snapshot returns the live terminals a subscription hears. c.mu must be
// held.
func (c *Core) snapshot(sub *subscription) []core.Terminal {
	out := []core.Terminal{}
	for _, tm := range c.terms {
		if tm.t.Live() && sub.matches(&tm.t, tm.t.Labels) {
			out = append(out, tm.record())
		}
	}
	return out
}

// emit sends one event about a terminal to every subscription that hears
// it. c.mu must be held.
func (c *Core) emit(tm *term, typ core.EventType, data any) {
	c.seq++
	params := map[string]any{"seq": c.seq, "type": typ, "terminal": tm.t.Address, "data": data}
	for s := range c.subs {
		if s.sub.matches(&tm.t, tm.t.Labels) {
			s.sendLine("event", params)
		}
	}
}

// setLabels applies a label change; subscribers that heard the terminal
// before or hear it now get labels, with the record when it newly
// matches. c.mu must be held.
func (c *Core) setLabels(tm *term, change map[string]string) {
	old := tm.t.Labels
	labels := maps.Clone(old)
	if labels == nil {
		labels = map[string]string{}
	}
	for k, v := range change {
		if v == "" {
			delete(labels, k)
		} else {
			labels[k] = v
		}
	}
	tm.t.Labels = labels
	c.seq++
	for s := range c.subs {
		before, after := s.sub.matches(&tm.t, old), s.sub.matches(&tm.t, labels)
		if !before && !after {
			continue
		}
		data := map[string]any{"labels": labels}
		if !before {
			data["record"] = tm.record()
		}
		s.sendLine("event", map[string]any{"seq": c.seq, "type": core.EventLabels, "terminal": tm.t.Address, "data": data})
	}
}
