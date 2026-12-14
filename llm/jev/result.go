package jev

import (
	"encoding/json"
	"fmt"

	"github.com/aurimasniekis/go-x/llm/core"
)

// Result is the reply to one [Client.Decide] call. Read typed answers with
// the Answer method of the questions you asked. A Result is read-only once
// returned and safe for concurrent use.
type Result struct {
	// Model is the model that answered, which may be a concrete version
	// behind the alias the client asked for (see [WithModel]). Log it.
	Model string
	// Usage holds the tokens the service reported: Input and Output are
	// set, the cache categories are nil. Output tokens are free of charge.
	Usage core.Usage
	// Raw is the response body exactly as the service sent it.
	Raw json.RawMessage

	answers map[string]json.RawMessage
}

// Has reports whether the response holds an answer named name.
func (r *Result) Has(name string) bool {
	_, ok := r.answers[name]
	return ok
}

// Cost prices the call with p: Jev bills input tokens only, so a pricing
// of Input "0.042" and Output "0" is the model's list price at the time of
// writing. This module ships no prices; take them from the vendor's models
// page. It returns the errors of [core.Pricing.Cost].
func (r *Result) Cost(p core.Pricing) (core.Cost, error) { return p.Cost(r.Usage) }

// decode finds the answer called name, checks its type is want and decodes
// it into v; it returns the answer's raw JSON.
func (r *Result) decode(name, want string, v any) (json.RawMessage, error) {
	raw, ok := r.answers[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrNoAnswer, name)
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, mismatch(name, err.Error())
	}
	if head.Type != want {
		return nil, mismatch(name, fmt.Sprintf("type is %q, want %q", head.Type, want))
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, mismatch(name, err.Error())
	}
	return raw, nil
}

func mismatch(name, why string) error {
	return &core.Error{
		Kind:     core.ErrorKindProtocol,
		Provider: providerName,
		Message:  fmt.Sprintf("answer %q: %s", name, why),
		Err:      ErrAnswerMismatch,
		Executed: true,
	}
}
