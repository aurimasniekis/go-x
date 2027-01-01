package policytest

import (
	"context"

	"github.com/aurimasniekis/go-x/policy/core"
)

// Difference is what changed for one case.
type Difference struct {
	Case   string  `json:"case"`
	Before Outcome `json:"before"`
	After  Outcome `json:"after"`
	// Added and Removed are the obligations only one of the two decisions has.
	// A changed parameter is one of each.
	Added   []policy.Obligation `json:"added,omitempty"`
	Removed []policy.Obligation `json:"removed,omitempty"`
	// ResultsBefore and ResultsAfter are set when the typed results differ.
	ResultsBefore []policy.Result `json:"results_before,omitempty"`
	ResultsAfter  []policy.Result `json:"results_after,omitempty"`
}

// Comparison lists the cases two programs decide differently. A case can be in
// several lists. A case whose evaluation starts or stops failing is always
// different. Advice, reasons and the order of obligations are not compared.
// Neither is one kind of failure with another, indeterminate with
// invalid_input, nor deny with none, which both refuse.
type Comparison struct {
	Total     int `json:"total"`
	Different int `json:"different"` // cases in at least one list

	// NewlyAllowed: the outcome is now allow and was not.
	NewlyAllowed []Difference `json:"newly_allowed,omitempty"`
	// NewlyApproval: the outcome is now require_approval and was not. Before
	// says whether that is stricter (allow) or looser (a refusal).
	NewlyApproval []Difference `json:"newly_approval,omitempty"`
	// NewlyDenied: the operation was permitted, with or without an approval,
	// and now is refused.
	NewlyDenied []Difference `json:"newly_denied,omitempty"`
	// ObligationsChanged: the obligations differ. A refusal has none, so a
	// case that is newly allowed with obligations is here too.
	ObligationsChanged []Difference `json:"obligations_changed,omitempty"`
	// ResultsChanged: the typed results differ.
	ResultsChanged []Difference `json:"results_changed,omitempty"`
	// NewlyFailing: the evaluation now fails and did not.
	NewlyFailing []Difference `json:"newly_failing,omitempty"`
	// NoLongerFailing: the evaluation failed and does not now. With typed
	// results an error can turn into an empty result without one.
	NoLongerFailing []Difference `json:"no_longer_failing,omitempty"`
}

// Equal reports whether no case differs.
func (c Comparison) Equal() bool { return c.Different == 0 }

// Compare evaluates every case with both programs at the same time and lists
// what differs. Expectations of the cases are not checked. Errors wrap
// ErrInvalidSuite, ErrInvalidOption, ErrTooLarge, policy.ErrInvalidPolicy for a
// program that was not compiled, or the context's error.
//
// It only knows the inputs given: no difference here does not mean that the two
// programs decide every input alike.
func Compare(ctx context.Context, before, after *policy.Program, cases []Case, opts ...Option) (Comparison, error) {
	cfg, err := newConfig(opts)
	if err != nil {
		return Comparison{}, err
	}
	if err := (Suite{Cases: cases}).validate(false); err != nil {
		return Comparison{}, err
	}
	out := Comparison{Total: len(cases)}
	detail := 0
	for _, c := range cases {
		at, err := cfg.at(ctx, c)
		if err != nil {
			return Comparison{}, err
		}
		old, err := before.Evaluate(ctx, c.Input, at)
		was, err := outcomeOf(old, err)
		if err != nil {
			return Comparison{}, err
		}
		d, err := after.Evaluate(ctx, c.Input, at)
		is, err := outcomeOf(d, err)
		if err != nil {
			return Comparison{}, err
		}
		diff := Difference{
			Case: c.Name, Before: was, After: is,
			Added:   difference(d.Obligations, old.Obligations),
			Removed: difference(old.Obligations, d.Obligations),
		}
		if out.add(&diff, old.Results, d.Results) {
			if err := cfg.keep(&detail, diff); err != nil {
				return Comparison{}, err
			}
		}
	}
	return out, nil
}

// add puts d into the lists it belongs to, and reports whether there was one.
func (c *Comparison) add(d *Difference, before, after []policy.Result) bool {
	results := !sameResults(before, after)
	if results {
		d.ResultsBefore, d.ResultsAfter = before, after
	}
	found := false
	for _, l := range []struct {
		list *[]Difference
		in   bool
	}{
		{&c.NewlyAllowed, d.After == OutcomeAllow && d.Before != OutcomeAllow},
		{&c.NewlyApproval, d.After == OutcomeRequireApproval && d.Before != OutcomeRequireApproval},
		{&c.NewlyDenied, d.Before.permits() && !d.After.permits()},
		{&c.ObligationsChanged, len(d.Added) > 0 || len(d.Removed) > 0},
		{&c.ResultsChanged, results},
		{&c.NewlyFailing, d.After.failed() && !d.Before.failed()},
		{&c.NoLongerFailing, d.Before.failed() && !d.After.failed()},
	} {
		if l.in {
			*l.list = append(*l.list, *d)
			found = true
		}
	}
	if found {
		c.Different++
	}
	return found
}
