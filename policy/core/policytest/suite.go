package policytest

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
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
// as json.Number. Errors wrap ErrInvalidSuite; policy.Problems says where they
// are.
func ParseJSON(data []byte) (Suite, error) {
	s, err := parseJSON(data)
	if err != nil {
		tree, found := document.JSONTree(data)
		return Suite{}, document.Locate(err, tree, found, suiteShape(), true)
	}
	return s, nil
}

func parseJSON(data []byte) (Suite, error) {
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
	var s Suite
	b, err := document.ToJSON(data)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrInvalidSuite, err)
	} else {
		s, err = parseJSON(b)
	}
	if err != nil {
		tree, found := document.YAMLTree(data)
		return Suite{}, document.Locate(err, tree, found, suiteShape(), true)
	}
	return s, nil
}

// DocumentSchema returns the JSON Schema (2020-12) of a test file,
// policy/test/v1, for editors. It is derived from [Suite]. It cannot express
// that case names are unique, which members of expect go together, or whether
// an input fits the schema of a set. It refuses null where the parser would
// read it as absent.
func DocumentSchema() []byte {
	out := suiteShape().JSONSchema(true)
	out["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	out["title"] = APIVersion
	// Maps of strings, numbers and booleans always encode.
	b, err := jsonv2.Marshal(out, jsonv2.Deterministic(true))
	if err != nil {
		return nil
	}
	return b
}

// suiteShape is the shape of a test file.
func suiteShape() *document.Shape {
	effects := []string{
		policy.EffectNone.String(), policy.EffectAllow.String(),
		policy.EffectRequireApproval.String(), policy.EffectDeny.String(),
	}
	return document.ShapeOf(reflect.TypeFor[Suite](), func(t reflect.Type, s *document.Shape) {
		describe := func(texts map[string]string) {
			for name, text := range texts {
				if f := s.Fields[name]; f != nil {
					f.Description = text
				}
			}
		}
		switch t {
		case reflect.TypeFor[Suite]():
			s.Required = []string{"apiVersion", "cases"}
			s.Fields["apiVersion"].Const = APIVersion
			s.Fields["cases"].NonEmpty = true
			describe(map[string]string{"apiVersion": "the version of the test format", "cases": "the cases"})
		case reflect.TypeFor[Case]():
			s.Required = []string{"name"}
			s.Fields["name"].NonEmpty = true
			describe(map[string]string{
				"name": "unique in the file", "now": "the time of the evaluation, RFC 3339",
				"input": "the input of the evaluation", "expect": "what it should give; needed to test",
			})
		case reflect.TypeFor[Expect]():
			s.Fields["effect"].Enum, s.Fields["effect"].NonEmpty = effects, true
			// "" expects no failure, as an absent error does.
			s.Fields["error"].Enum = []string{string(OutcomeIndeterminate), string(OutcomeInvalidInput), ""}
			describe(map[string]string{
				"effect": "the expected effect", "error": "the expected failure, instead of an effect",
				"obligations": "all obligations of the decision", "results": "all typed results, in order",
				"reasons": "rules that must be among the reasons, as <policy>/<rule>",
			})
		case reflect.TypeFor[policy.Obligation]():
			s.Required = []string{"type"}
			describe(map[string]string{"type": "an obligation type", "parameters": "its parameters"})
		case reflect.TypeFor[policy.Result]():
			describe(map[string]string{"type": "a result type", "parameters": "its parameters"})
		}
	})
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

// validate checks the cases. Run also needs an expectation in each. The error
// is the first problem and lists them all.
func (s Suite) validate(expect bool) error {
	var (
		first    error
		problems []document.Problem
	)
	fail := func(path, message string, err error) {
		if first == nil {
			first = err
		}
		if len(problems) < document.MaxProblems {
			problems = append(problems, document.Problem{Path: path, Message: message})
		}
	}
	if len(s.Cases) == 0 {
		fail("/cases", "no cases", fmt.Errorf("%w: no cases", ErrInvalidSuite))
	}
	seen := make(map[string]bool, len(s.Cases))
	for i, c := range s.Cases {
		at := "/cases/" + strconv.Itoa(i)
		switch {
		case c.Name == "":
			fail(at+"/name", "the case has no name", fmt.Errorf("%w: case %d has no name", ErrInvalidSuite, i+1))
		case seen[c.Name]:
			fail(at+"/name", "this name is there twice", fmt.Errorf("%w: case %q is there twice", ErrInvalidSuite, c.Name))
		}
		seen[c.Name] = true
		e := c.Expect
		if e == nil {
			if expect {
				fail(at+"/expect", "the case expects nothing",
					fmt.Errorf("%w: case %q expects nothing", ErrInvalidSuite, c.Name))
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
			fail(at+"/expect", why, fmt.Errorf("%w: case %q: %s", ErrInvalidSuite, c.Name, why))
		}
	}
	if first == nil {
		return nil
	}
	return &document.Error{Err: first, Problems: problems}
}
