package router

import (
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/llm/core"
)

// ErrInvalidOption is returned, wrapped, by [New] and [NewTokenBucket] for
// an invalid candidate or option.
var ErrInvalidOption = errors.New("router: invalid option")

// ErrNoCandidates is matched by the error of a call for which no candidate
// could be tried: every one was filtered out, cooling down, unavailable or
// over its rate limit. The [Decision] lists why. When candidates were
// cooling down, the error also wraps the [*core.Error] that put the one
// recovering first into its cooldown.
var ErrNoCandidates = errors.New("router: no candidate available")

// Candidate is one provider and model a [Router] may send requests to.
// The zero values of the optional fields mean "not declared".
type Candidate struct {
	// Name identifies the candidate in decisions, health sources and
	// limiters, and must be unique within a router. The default is the
	// provider's name, followed by "/" and the model when Model is set.
	Name string
	// Provider serves the requests. Required.
	Provider core.Provider
	// Model replaces [core.Request.Model] for this candidate when not
	// empty.
	Model string
	// Capabilities is what the candidate supports. A required capability
	// declared [core.No] excludes the candidate; one that is
	// [core.Unknown] keeps it, with a note in the [Decision] (no note is
	// made for a candidate that declares nothing at all).
	Capabilities core.Capabilities
	// Pricing is the candidate's price list, used by [Cheapest]. Without
	// it the candidate is ordered after priced ones.
	Pricing *core.Pricing
	// Priority groups candidates: lower values are tried first, and the
	// [Strategy] orders candidates within a group. The default is 0.
	Priority int
	// Weight is the relative share of the candidate under [Weighted],
	// within its priority group. Zero means 1; it must not be negative.
	Weight int
}

// normalize returns c with its default name, or an error for an invalid
// candidate.
func (c Candidate) normalize() (Candidate, error) {
	if c.Provider == nil {
		return c, fmt.Errorf("%w: candidate %q has no provider", ErrInvalidOption, c.Name)
	}
	if c.Weight < 0 {
		return c, fmt.Errorf("%w: candidate %q has a negative weight", ErrInvalidOption, c.Name)
	}
	if c.Weight == 0 {
		c.Weight = 1
	}
	if c.Name == "" {
		c.Name = c.Provider.Name()
		if c.Model != "" {
			c.Name += "/" + c.Model
		}
	}
	return c, nil
}
