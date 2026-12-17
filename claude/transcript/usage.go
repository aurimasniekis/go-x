package transcript

import (
	"fmt"
	"iter"
	"maps"
)

// Usage is the token usage and cost of a set of records.
type Usage struct {
	// Models maps a model name to its token counts. Messages with no
	// model are counted under "".
	Models map[string]TokenCounts
	// CostUSD is Claude's own cost estimate, the last one seen in the
	// records, or nil when none was recorded. The record field it comes
	// from (totalCostUSD) is unverified against real transcripts.
	CostUSD *float64
	// UnknownModelCost is true when a record said Claude could not price
	// one of the models, so CostUSD is a lower bound.
	UnknownModelCost bool
	// Reported is the per-model totals of the last cost-state record seen,
	// or nil when there was none. It is kept apart from Models: Claude
	// writes it late and it can count requests that have no assistant
	// record, so the two need not agree.
	Reported map[string]ModelUsage
}

// Total returns the token counts of all models added together.
func (u Usage) Total() TokenCounts {
	var t TokenCounts
	for _, c := range u.Models {
		t = t.Add(c)
	}
	return t
}

// UsageCounter folds records into a [Usage] across any number of scans.
// Assistant records repeat while a message streams, each carrying the
// usage so far, so for every message ID only the last usage counts, even
// when the repeats fall into different scans. A record with no message ID
// counts as its own message. Records without usage, and usage that is
// all zero (such as the synthetic records of API errors), are ignored.
//
// The counter remembers one entry per message ID for the life of the
// counter; [UsageCounter.State] and [UsageCounter.Restore] persist it
// across restarts. The zero value is ready to use. A UsageCounter is not safe for
// concurrent use.
type UsageCounter struct {
	byID  map[string]usageSlot
	order []string
	anon  map[string]TokenCounts
	cost  *float64
	unk   bool
	rep   map[string]ModelUsage
}

type usageSlot struct {
	model string
	c     TokenCounts
}

// Feed processes one record.
func (c *UsageCounter) Feed(r Record) {
	if r.CostUSD != nil {
		v := *r.CostUSD
		c.cost = &v
	}
	c.unk = c.unk || r.UnknownModelCost
	if len(r.ModelUsage) > 0 {
		c.rep = maps.Clone(r.ModelUsage)
	}
	m := r.Message
	if m == nil || m.Usage == nil || m.Usage.Total() == 0 {
		return
	}
	if m.ID == "" {
		if c.anon == nil {
			c.anon = map[string]TokenCounts{}
		}
		c.anon[m.Model] = c.anon[m.Model].Add(*m.Usage)
		return
	}
	if c.byID == nil {
		c.byID = map[string]usageSlot{}
	}
	if _, seen := c.byID[m.ID]; !seen {
		c.order = append(c.order, m.ID)
	}
	c.byID[m.ID] = usageSlot{model: m.Model, c: *m.Usage}
}

// Scan feeds every record of recs to the counter and returns the first
// error of recs; the records before it are counted.
func (c *UsageCounter) Scan(recs iter.Seq2[Record, error]) error {
	for r, err := range recs {
		if err != nil {
			return fmt.Errorf("transcript: scan usage: %w", err)
		}
		c.Feed(r)
	}
	return nil
}

// Usage returns the usage of all records fed so far. It does not reset
// the counter, and the returned value shares nothing with it.
func (c *UsageCounter) Usage() Usage {
	u := Usage{Models: map[string]TokenCounts{}, UnknownModelCost: c.unk, Reported: maps.Clone(c.rep)}
	if c.cost != nil {
		v := *c.cost
		u.CostUSD = &v
	}
	for _, id := range c.order {
		s := c.byID[id]
		u.Models[s.model] = u.Models[s.model].Add(s.c)
	}
	for model, t := range c.anon {
		u.Models[model] = u.Models[model].Add(t)
	}
	return u
}

// SumUsage folds records into a [Usage] with a fresh [UsageCounter]. It
// stops at the first error of recs and returns it with the usage folded
// up to that point. To count a session over several scans, keep one
// [UsageCounter] instead.
func SumUsage(recs iter.Seq2[Record, error]) (Usage, error) {
	var c UsageCounter
	err := c.Scan(recs)
	return c.Usage(), err
}

// UsageState is the persistable state of a [UsageCounter]. It marshals to
// JSON. Store it next to the scanner offset ([Scanner.Offset]) and give
// it back with [UsageCounter.Restore], so a restarted process continues
// from that offset and a message whose records straddle it is still
// counted once.
type UsageState struct {
	// Messages holds the last usage seen per message ID, in first-seen
	// order.
	Messages []UsageMessage `json:"messages,omitempty"`
	// Anonymous holds the summed usage of records with no message ID,
	// per model.
	Anonymous map[string]TokenCounts `json:"anonymous,omitempty"`
	// CostUSD is the last cost estimate seen, or nil.
	CostUSD *float64 `json:"costUSD,omitempty"`
	// UnknownModelCost is true once a record reported an unpriced model.
	UnknownModelCost bool `json:"unknownModelCost,omitempty"`
	// Reported is the per-model totals of the last cost-state record seen.
	Reported map[string]ModelUsage `json:"reported,omitempty"`
}

// UsageMessage is the last usage seen for one message ID.
type UsageMessage struct {
	ID     string      `json:"id"`
	Model  string      `json:"model"`
	Counts TokenCounts `json:"counts"`
}

// State returns the state of the counter. It shares nothing with the
// counter.
func (c *UsageCounter) State() UsageState {
	s := UsageState{UnknownModelCost: c.unk, CostUSD: cloneFloat(c.cost), Reported: maps.Clone(c.rep)}
	for _, id := range c.order {
		slot := c.byID[id]
		s.Messages = append(s.Messages, UsageMessage{ID: id, Model: slot.model, Counts: slot.c})
	}
	if len(c.anon) > 0 {
		s.Anonymous = make(map[string]TokenCounts, len(c.anon))
		maps.Copy(s.Anonymous, c.anon)
	}
	return s
}

// Restore replaces the state of the counter, for example with one saved
// by [UsageCounter.State]. A repeated message ID in s keeps its last
// entry.
func (c *UsageCounter) Restore(s UsageState) {
	*c = UsageCounter{cost: cloneFloat(s.CostUSD), unk: s.UnknownModelCost}
	if len(s.Reported) > 0 {
		c.rep = maps.Clone(s.Reported)
	}
	for _, m := range s.Messages {
		if c.byID == nil {
			c.byID = map[string]usageSlot{}
		}
		if _, seen := c.byID[m.ID]; !seen {
			c.order = append(c.order, m.ID)
		}
		c.byID[m.ID] = usageSlot{model: m.Model, c: m.Counts}
	}
	if len(s.Anonymous) > 0 {
		c.anon = make(map[string]TokenCounts, len(s.Anonymous))
		maps.Copy(c.anon, s.Anonymous)
	}
}

func cloneFloat(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
