package policytest

import (
	"context"
	"fmt"
	"slices"

	"github.com/aurimasniekis/go-x/policy/core"
)

// Report is what Run found.
type Report struct {
	Total    int       `json:"total"`
	Failures []Failure `json:"failures,omitempty"` // in case order
	Coverage Coverage  `json:"coverage"`
}

// Passed reports whether the report is of a run without failures. The zero
// Report has not passed.
func (r Report) Passed() bool { return r.Total > 0 && len(r.Failures) == 0 }

// Failure is one case that did not give what it expected.
type Failure struct {
	Case     string   `json:"case"`
	Problems []string `json:"problems"`
}

// RuleCoverage counts what the cases of a run did with one rule or default.
// A case that skipped the rule counts nowhere.
type RuleCoverage struct {
	policy.RuleRef

	Matched    int `json:"matched"`     // the condition held, or the default was used
	NotMatched int `json:"not_matched"` // the condition did not hold
	Failed     int `json:"failed"`      // an expression failed
}

// Coverage is the rules of a program in the order of Program.Rules.
type Coverage []RuleCoverage

// Uncovered returns the rules and defaults that no case matched, disabled ones
// left out.
func (c Coverage) Uncovered() []policy.RuleRef {
	var out []policy.RuleRef
	for _, r := range c {
		if !r.Disabled && r.Matched == 0 {
			out = append(out, r.RuleRef)
		}
	}
	return out
}

// Percent is the share of the rules and defaults that are not disabled and that
// at least one case matched, rounded down. It is 100 if there is none.
func (c Coverage) Percent() int {
	enabled := 0
	for _, r := range c {
		if !r.Disabled {
			enabled++
		}
	}
	if enabled == 0 {
		return 100
	}
	return (enabled - len(c.Uncovered())) * 100 / enabled
}

// Run evaluates every case of the suite and compares the result with what the
// case expects. A case that fails is in the report, not an error. Errors wrap
// ErrInvalidSuite, ErrInvalidOption, ErrTooLarge, policy.ErrInvalidPolicy for
// a program that was not compiled, or the context's error.
func Run(ctx context.Context, p *policy.Program, s Suite, opts ...Option) (Report, error) {
	cfg, err := newConfig(opts)
	if err != nil {
		return Report{}, err
	}
	if s.APIVersion != "" && s.APIVersion != APIVersion {
		return Report{}, fmt.Errorf("%w: unknown apiVersion %q", ErrInvalidSuite, s.APIVersion)
	}
	if err := s.validate(true); err != nil {
		return Report{}, err
	}
	report := Report{Total: len(s.Cases)}
	detail := 0
	index := map[[2]string]int{} // policy and rule; policy IDs are unique in a set
	for i, ref := range p.Rules() {
		report.Coverage = append(report.Coverage, RuleCoverage{RuleRef: ref})
		index[[2]string{ref.Policy, ref.Rule}] = i
	}
	for _, c := range s.Cases {
		at, err := cfg.at(ctx, c)
		if err != nil {
			return Report{}, err
		}
		d, trace, err := p.Explain(ctx, c.Input, at)
		got, err := outcomeOf(d, err)
		if err != nil {
			return Report{}, err
		}
		report.Coverage.add(index, trace)
		if problems := check(*c.Expect, got, d); len(problems) > 0 {
			failure := Failure{Case: c.Name, Problems: problems}
			if err := cfg.keep(&detail, failure); err != nil {
				return Report{}, err
			}
			report.Failures = append(report.Failures, failure)
		}
	}
	return report, nil
}

func (c Coverage) add(index map[[2]string]int, trace *policy.Trace) {
	for _, l := range trace.Layers {
		for _, p := range l.Policies {
			for _, r := range p.Rules {
				i, ok := index[[2]string{p.ID, r.ID}]
				if !ok {
					continue
				}
				switch r.State {
				case policy.StateMatched:
					c[i].Matched++
				case policy.StateNotMatched:
					c[i].NotMatched++
				case policy.StateFailed:
					c[i].Failed++
				}
			}
		}
	}
}

func check(want Expect, got Outcome, d policy.Decision) []string {
	expected := want.Error
	if expected == "" && want.Effect != nil {
		expected = Outcome(want.Effect.String())
	}
	if expected == "" {
		expected = OutcomeNone // only results were given
	}
	if got != expected {
		return []string{fmt.Sprintf("outcome: got %s, want %s", got, expected)}
	}
	if got.failed() {
		return nil
	}
	var out []string
	if missing := difference(want.Obligations, d.Obligations); len(missing) > 0 {
		out = append(out, "obligations missing: "+key(missing))
	}
	if extra := difference(d.Obligations, want.Obligations); len(extra) > 0 {
		out = append(out, "obligations not expected: "+key(extra))
	}
	if !sameResults(want.Results, d.Results) {
		out = append(out, fmt.Sprintf("results: got %s, want %s", key(d.Results), key(want.Results)))
	}
	reasons := make([]string, 0, len(d.Reasons))
	for _, r := range d.Reasons {
		if r.Policy == "" {
			continue
		}
		rule := r.Rule
		if rule == "" {
			rule = "(default)"
		}
		reasons = append(reasons, r.Policy+"/"+rule)
	}
	for _, r := range want.Reasons {
		if !slices.Contains(reasons, r) {
			out = append(out, fmt.Sprintf("reason %q missing, got %q", r, reasons))
		}
	}
	return out
}

// TB is the part of testing.TB that Check uses.
type TB interface {
	Helper()
	Context() context.Context
	Errorf(format string, args ...any)
}

// Check is Run in a Go test: it reports every failed case, and an error of Run,
// with tb.Errorf, and returns the report.
func Check(tb TB, p *policy.Program, s Suite, opts ...Option) Report {
	tb.Helper()
	report, err := Run(tb.Context(), p, s, opts...)
	if err != nil {
		tb.Errorf("%v", err)
	}
	for _, f := range report.Failures {
		for _, problem := range f.Problems {
			tb.Errorf("case %q: %s", f.Case, problem)
		}
	}
	return report
}
