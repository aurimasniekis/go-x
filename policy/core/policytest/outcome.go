package policytest

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
)

// Outcome is how one evaluation ended: the effect of the decision, or why there
// is none.
type Outcome string

// The outcomes. Only OutcomeAllow permits by itself and
// OutcomeRequireApproval with an approval; every other one refuses.
const (
	OutcomeAllow           Outcome = "allow"
	OutcomeRequireApproval Outcome = "require_approval"
	OutcomeDeny            Outcome = "deny"
	OutcomeNone            Outcome = "none" // no effect: typed results, or nothing matched
	OutcomeIndeterminate   Outcome = "indeterminate"
	OutcomeInvalidInput    Outcome = "invalid_input"
)

func (o Outcome) failed() bool { return o == OutcomeIndeterminate || o == OutcomeInvalidInput }

// permits reports whether the operation may run, with or without an approval.
func (o Outcome) permits() bool { return o == OutcomeAllow || o == OutcomeRequireApproval }

// outcomeOf classifies the result of Evaluate or Explain. An error that says
// nothing about the input, such as the context's, is returned.
func outcomeOf(d policy.Decision, err error) (Outcome, error) {
	switch {
	case errors.Is(err, policy.ErrIndeterminate):
		return OutcomeIndeterminate, nil
	case errors.Is(err, policy.ErrInvalidInput):
		return OutcomeInvalidInput, nil
	case err != nil:
		return "", fmt.Errorf("policytest: %w", err)
	}
	return Outcome(d.Effect.String()), nil
}

type config struct {
	clock     func() time.Time
	maxDetail int // 0: no bound
}

// WithMaxDetail makes Run, Check and Compare stop with ErrTooLarge once what
// they would report about cases is over n bytes as JSON, so that a run over
// large decisions does not hold them all. The default is no bound.
func WithMaxDetail(n int) Option {
	return func(c *config) error {
		if n <= 0 {
			return fmt.Errorf("%w: the detail bound must be positive", ErrInvalidOption)
		}
		c.maxDetail = n
		return nil
	}
}

// keep adds the size of v to used and refuses it past the bound.
func (c config) keep(used *int, v any) error {
	if c.maxDetail == 0 {
		return nil
	}
	if *used += len(key(v)); *used > c.maxDetail {
		return fmt.Errorf("%w: over %d bytes", ErrTooLarge, c.maxDetail)
	}
	return nil
}

// Option changes one call of Run, Check or Compare.
type Option func(*config) error

// WithClock sets "now" for cases without one. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		c.clock = now
		return nil
	}
}

func newConfig(opts []Option) (config, error) {
	c := config{clock: time.Now}
	for _, opt := range opts {
		if err := opt(&c); err != nil {
			return c, err
		}
	}
	return c, nil
}

// at returns the time of a case, checking the context first.
func (c config) at(ctx context.Context, tc Case) (policy.EvalOption, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("policytest: %w", err)
	}
	now := tc.Now
	if now.IsZero() {
		now = c.clock()
	}
	return policy.At(now), nil
}

// key is the text two equal values share: compact JSON with sorted keys.
// Integers keep every digit.
func key(v any) string {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(b)
}

// difference returns the obligations of a that b does not have, counting
// repeats.
func difference(a, b []policy.Obligation) []policy.Obligation {
	left := make([]string, len(b))
	for i, o := range b {
		left[i] = obligationKey(o)
	}
	var out []policy.Obligation
	for _, o := range a {
		if i := slices.Index(left, obligationKey(o)); i >= 0 {
			left = slices.Delete(left, i, i+1)
			continue
		}
		out = append(out, o)
	}
	return out
}

func obligationKey(o policy.Obligation) string {
	if len(o.Parameters) == 0 {
		o.Parameters = nil
	}
	return key(o)
}

func sameResults(a, b []policy.Result) bool {
	return slices.EqualFunc(a, b, func(x, y policy.Result) bool {
		if len(x.Parameters) == 0 {
			x.Parameters = nil
		}
		if len(y.Parameters) == 0 {
			y.Parameters = nil
		}
		return key(x) == key(y)
	})
}
