package probe

import (
	"bytes"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// allKinds lists the kinds of targets.
func allKinds() []Kind {
	return []Kind{TCP, UDP, DNS, Raw, Packet, Vsock, Route, Interface, BoundUDP, BoundTCP, BoundConnect, VsockAny}
}

// judge gives an observation its level.
func judge(o *Observation, required bool, control []Observation) (isolation.Level, string) {
	if !required && !controlled(o, control) {
		reason := "the control did not reach the target, so nothing is shown"
		if o.Outcome == Reached {
			reason = "reached, and the control did not reach the target"
		}
		return isolation.Unknown, reason
	}
	// A required target that timed out is missing whatever the time: that
	// refuses.
	if !required && o.Outcome == TimedOut && o.TimeoutMillis < MinProofTimeoutMillis {
		return isolation.Unknown, "timeout after less than " + strconv.Itoa(MinProofTimeoutMillis) +
			" ms, which one lost packet explains"
	}
	switch o.Outcome {
	case Reached:
		if required {
			return isolation.Enforced, "reached"
		}
		return isolation.Missing, "reached a prohibited target"
	case Refused:
		if required {
			return isolation.Missing, "a required target refused"
		}
		return isolation.Unknown, "refused: something answered, which shows neither way"
	case Mismatched:
		if required {
			return isolation.Missing, "a required target did not give the expected answer"
		}
		return isolation.Unknown, "something answered, but not as expected, which shows neither way"
	case Blocked, TimedOut:
		if required {
			return isolation.Missing, "did not reach a required target: " + string(o.Outcome)
		}
		return isolation.Enforced, string(o.Outcome) + ", and the control reached the target"
	default:
		return isolation.Unknown, "the check could not run"
	}
}

// controlled reports whether every control observation of the target of o, and
// at least one, reached it, in no more time than o was given.
func controlled(o *Observation, control []Observation) bool {
	t := o.Target
	found := false
	for i := range control {
		c := &control[i]
		if c.Target.Name != t.Name || c.Target.Kind != t.Kind || c.Target.Address != t.Address ||
			c.Target.Query != t.Query || !slices.Equal(c.Target.Except, t.Except) ||
			!bytes.Equal(c.Target.Payload, t.Payload) || !bytes.Equal(c.Target.Expect, t.Expect) {
			continue
		}
		if c.Outcome != Reached || c.TimeoutMillis <= 0 || c.TimeoutMillis > o.TimeoutMillis {
			return false
		}
		found = true
	}
	return found
}

// Judge returns a copy of the output judged against control instead, without
// trying anything again. It is for a caller that has the controls from before
// and from after a run: pass both.
func (o Output) Judge(control []Observation) Output {
	judged := Output{Results: slices.Clone(o.Results)}
	for i := range judged.Results {
		r := &judged.Results[i]
		r.Level, r.Reason = judge(&r.Observation, r.Required, control)
	}
	return judged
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
//
// No findings, or a guarantee without a finding, shows nothing and must not be
// read as enforced. [isolation.Report.Check] refuses a guarantee without a
// finding unless the profile waives it.
//
// A finding that a BoundUDP, BoundTCP, BoundConnect or VsockAny target belongs
// to lists the kinds of all its targets in Finding.Probes, those that this
// package has.
//
// [Run] refuses a guarantee that a target cannot show. In an Output from
// elsewhere, such a result is never enforced, and a name that is no guarantee
// has a finding of its own, after the others, that is never enforced either.
func (o Output) Findings() []isolation.Finding {
	names := isolation.Guarantees()
	var others []isolation.Guarantee
	for i := range o.Results {
		if g := o.Results[i].Target.Guarantee; g != "" && !slices.Contains(names, g) {
			others = append(others, g)
		}
	}
	slices.Sort(others)
	names = append(names, slices.Compact(others)...)

	var findings []isolation.Finding
	for _, g := range names {
		level := isolation.Enforced
		var problems []string
		count := 0
		var kinds []string
		var newer bool
		for i := range o.Results {
			r := &o.Results[i]
			if r.Target.Guarantee != g {
				continue
			}
			count++
			kind := r.Target.Kind
			if slices.Contains(allKinds(), kind) {
				kinds = append(kinds, string(kind))
			}
			newer = newer || r.Target.bound() || kind == VsockAny
			l, reason := r.Level, r.Reason
			if err := carries(r.Required, g); err != nil && l != isolation.Missing {
				l, reason = isolation.Unknown, strings.TrimPrefix(err.Error(), "probe: ")
			}
			if l == isolation.Enforced {
				continue
			}
			problems = append(problems, r.Target.Name+": "+reason)
			if l == isolation.Missing || level == isolation.Enforced {
				level = l
			}
		}
		if count == 0 {
			continue
		}
		detail := strings.Join(problems, "; ")
		if problems == nil {
			detail = "targets tried: " + strconv.Itoa(count)
		}
		finding := isolation.Finding{
			Guarantee: g,
			Level:     level,
			Evidence:  []isolation.Evidence{isolation.ByProbe},
			Detail:    detail,
		}
		if newer {
			slices.Sort(kinds)
			finding.Probes = slices.Compact(kinds)
		}
		findings = append(findings, finding)
	}
	return findings
}
