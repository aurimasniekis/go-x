package probe

import (
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// judge gives an observation its level.
func judge(o *Observation, required bool, control []Observation) (isolation.Level, string) {
	if !required && !controlled(o.Target, control) {
		reason := "the control did not reach the target, so nothing is shown"
		if o.Outcome == Reached {
			reason = "reached, and the control did not reach the target"
		}
		return isolation.Unknown, reason
	}
	switch o.Outcome {
	case Reached:
		if required {
			return isolation.Enforced, "reached"
		}
		return isolation.Missing, "reached a prohibited target"
	case Blocked, TimedOut:
		if required {
			return isolation.Missing, "did not reach a required target: " + string(o.Outcome)
		}
		return isolation.Enforced, string(o.Outcome) + ", and the control reached the target"
	default:
		return isolation.Unknown, "the check could not run"
	}
}

// controlled reports whether every control observation of t, and at least one,
// reached it.
func controlled(t Target, control []Observation) bool {
	found := false
	for i := range control {
		c := &control[i]
		if c.Target.Name != t.Name || c.Target.Kind != t.Kind || c.Target.Address != t.Address ||
			c.Target.Query != t.Query || !slices.Equal(c.Target.Except, t.Except) {
			continue
		}
		if c.Outcome != Reached {
			return false
		}
		found = true
	}
	return found
}

// Observations returns what was observed, without the judgement: the form that
// Input.Control takes.
func (o Output) Observations() []Observation {
	all := make([]Observation, len(o.Results))
	for i := range o.Results {
		all[i] = o.Results[i].Observation
	}
	return all
}

// Findings folds the results into one finding per guarantee, in the order of
// [isolation.Guarantees]. A guarantee is missing if any of its targets is,
// else unknown if any is, else enforced. Results without a guarantee are left
// out, and so are guarantees that no target tests. The evidence is the probe:
// a platform adds what it reads back from its own configuration.
func (o Output) Findings() []isolation.Finding {
	var findings []isolation.Finding
	for _, g := range isolation.Guarantees() {
		level := isolation.Enforced
		var problems []string
		count := 0
		for i := range o.Results {
			r := &o.Results[i]
			if r.Target.Guarantee != g {
				continue
			}
			count++
			if r.Level == isolation.Enforced {
				continue
			}
			problems = append(problems, r.Target.Name+": "+r.Reason)
			if r.Level == isolation.Missing || level == isolation.Enforced {
				level = r.Level
			}
		}
		if count == 0 {
			continue
		}
		detail := strings.Join(problems, "; ")
		if problems == nil {
			detail = "targets tried: " + strconv.Itoa(count)
		}
		findings = append(findings, isolation.Finding{
			Guarantee: g,
			Level:     level,
			Evidence:  []isolation.Evidence{isolation.ByProbe},
			Detail:    detail,
		})
	}
	return findings
}
