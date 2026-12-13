package transcript

import (
	"fmt"
	"iter"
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
// counter. The zero value is ready to use. A UsageCounter is not safe for
// concurrent use.
type UsageCounter struct {
	byID  map[string]usageSlot
	order []string
	anon  map[string]TokenCounts
	cost  *float64
	unk   bool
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
	u := Usage{Models: map[string]TokenCounts{}, UnknownModelCost: c.unk}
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
