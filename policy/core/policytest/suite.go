package policytest

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/internal/document"
)

// APIVersion is the version of the test file format.
const APIVersion = "policy/test/v1"

var (
	// ErrInvalidSuite is returned by ParseJSON, ParseYAML, Run and Compare for
	// a suite or case that cannot be used.
	ErrInvalidSuite = errors.New("policytest: invalid suite")
	// ErrTooLarge is returned by Run and Compare when what they report is over
	// the bound of WithMaxDetail.
	ErrTooLarge = errors.New("policytest: report too large")
	// ErrInvalidOption is returned by Run and Compare for a bad option.
	ErrInvalidOption = errors.New("policytest: invalid option")
)

// Suite is the cases of a test file.
type Suite struct {
	APIVersion string `json:"apiVersion,omitempty"` // "" means APIVersion
	Cases      []Case `json:"cases"`
}

// Case is one input and what the policies should say about it.
type Case struct {
	Name string    `json:"name"`         // unique in a suite
	Now  time.Time `json:"now,omitzero"` // zero: the clock of the call
	// Input is what Program.Evaluate takes: a struct or a map with string keys.
	Input any `json:"input"`
	// Expect is required by Run and ignored by Compare.
	Expect *Expect `json:"expect,omitempty"`
}

// Expect is what a case should give. Exactly one of Effect and Error is set, or
// neither when Results is.
type Expect struct {
	Effect *policy.Effect `json:"effect,omitempty"`
	// Error is OutcomeIndeterminate or OutcomeInvalidInput when the evaluation
	// should fail.
	Error Outcome `json:"error,omitempty"`
	// Obligations are all the obligations of the decision, in any order. Leaving
	// them out means the decision has none.
	Obligations []policy.Obligation `json:"obligations,omitempty"`
	// Results are all the typed results, in order. Leaving them out means the
	// decision has none.
	Results []policy.Result `json:"results,omitempty"`
	// Reasons are rules that must be among the reasons of the decision, written
	// "<policy>/<rule>", or "<policy>/(default)" for a default. Others may be
	// there too.
	Reasons []string `json:"reasons,omitempty"`
}

// ParseJSON reads a test file. Unknown fields, duplicate keys and documents
// over 1 MiB are refused and apiVersion is required. Numbers of inputs are kept
// as json.Number. Errors wrap ErrInvalidSuite.
func ParseJSON(data []byte) (Suite, error) {
	var s Suite
	if err := document.Unmarshal(data, &s); err != nil {
		return Suite{}, fmt.Errorf("%w: %w", ErrInvalidSuite, err)
	}
	if s.APIVersion != APIVersion {
		return Suite{}, fmt.Errorf("%w: apiVersion must be %q", ErrInvalidSuite, APIVersion)
	}
	for i := range s.Cases {
		if e := s.Cases[i].Expect; e != nil {
			for j := range e.Obligations {
				e.Obligations[j].Parameters = numbers(e.Obligations[j].Parameters)
			}
			for j := range e.Results {
				e.Results[j].Parameters = numbers(e.Results[j].Parameters)
			}
		}
	}
	if err := s.validate(false); err != nil {
		return Suite{}, err
	}
	return s, nil
}

// ParseYAML is ParseJSON for one YAML document, with the restrictions of
// policy.ParseYAML: quote times, such as now.
func ParseYAML(data []byte) (Suite, error) {
	b, err := document.ToJSON(data)
	if err != nil {
		return Suite{}, fmt.Errorf("%w: %w", ErrInvalidSuite, err)
	}
	return ParseJSON(b)
}

// numbers turns the json.Number values of expected parameters into int or
// float64, which encode like the values of a decision.
func numbers(m map[string]any) map[string]any {
	for k, v := range m {
		m[k] = number(v)
	}
	return m
}

func number(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, err := x.Float64()
		if err != nil || math.IsInf(f, 0) {
			return x
		}
		return f
	case []any:
		for i := range x {
			x[i] = number(x[i])
		}
	case map[string]any:
		numbers(x)
	}
	return v
}

// validate checks the cases. Run also needs an expectation in each.
func (s Suite) validate(expect bool) error {
	if len(s.Cases) == 0 {
		return fmt.Errorf("%w: no cases", ErrInvalidSuite)
	}
	seen := make(map[string]bool, len(s.Cases))
	for i, c := range s.Cases {
		switch {
		case c.Name == "":
			return fmt.Errorf("%w: case %d has no name", ErrInvalidSuite, i+1)
		case seen[c.Name]:
			return fmt.Errorf("%w: case %q is there twice", ErrInvalidSuite, c.Name)
		}
		seen[c.Name] = true
		e := c.Expect
		if e == nil {
			if expect {
				return fmt.Errorf("%w: case %q expects nothing", ErrInvalidSuite, c.Name)
			}
			continue
		}
		var why string
		switch {
		case e.Error != "" && e.Error != OutcomeIndeterminate && e.Error != OutcomeInvalidInput:
			why = "error must be indeterminate or invalid_input"
		case e.Error != "" && (e.Effect != nil || len(e.Obligations) > 0 || len(e.Results) > 0 || len(e.Reasons) > 0):
			why = "an expected error goes with nothing else"
		case e.Error == "" && e.Effect == nil && len(e.Results) == 0:
			why = "expect needs an effect, an error or results"
		}
		if why != "" {
			return fmt.Errorf("%w: case %q: %s", ErrInvalidSuite, c.Name, why)
		}
	}
	return nil
}
