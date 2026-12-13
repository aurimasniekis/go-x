package transcript

import "iter"

// Usage is the token usage and cost of a set of records.
type Usage struct {
	// Models maps a model name to its token counts. Messages with no
	// model are counted under "".
	Models map[string]TokenCounts
	// CostUSD is Claude's own cost estimate, the last one seen in the
	// records, or nil when none was recorded.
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

// SumUsage folds records into a [Usage]. Assistant records repeat while a
// message streams, each carrying the usage so far, so for every message
// ID only the last usage counts; a record with no message ID counts
// as its own message. Records without usage are ignored.
//
// SumUsage stops at the first error of recs and returns it with the usage
// folded up to that point.
func SumUsage(recs iter.Seq2[Record, error]) (Usage, error) {
	type slot struct {
		model string
		c     TokenCounts
	}
	byID := map[string]slot{}
	var anon []slot
	var order []string
	u := Usage{Models: map[string]TokenCounts{}}
	var ferr error
	for r, err := range recs {
		if err != nil {
			ferr = err
			break
		}
		if r.CostUSD != nil {
			c := *r.CostUSD
			u.CostUSD = &c
		}
		u.UnknownModelCost = u.UnknownModelCost || r.UnknownModelCost
		m := r.Message
		if m == nil || m.Usage == nil {
			continue
		}
		s := slot{model: m.Model, c: *m.Usage}
		if m.ID == "" {
			anon = append(anon, s)
			continue
		}
		if _, seen := byID[m.ID]; !seen {
			order = append(order, m.ID)
		}
		byID[m.ID] = s
	}
	for _, id := range order {
		s := byID[id]
		u.Models[s.model] = u.Models[s.model].Add(s.c)
	}
	for _, s := range anon {
		u.Models[s.model] = u.Models[s.model].Add(s.c)
	}
	return u, ferr
}
