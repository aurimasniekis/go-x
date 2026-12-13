package jev

import (
	"encoding/json"
	"errors"
	"fmt"
)

var errNotContainer = errors.New("not a JSON object or array")

// State is the content every question of one request is asked about.
// Jev accepts a string, a JSON object or an array of strings; build one with
// [Text], [Lines] or [Object]. The zero State is empty and is rejected by
// [Client.Decide] with [ErrInvalidState].
//
// The whole request, state plus questions, may not exceed the model's
// context (64k tokens by default, see [WithLongContext]); Jev reports an
// overlong request as [core.ErrContextLength].
//
// A State is immutable and safe for concurrent use.
type State struct {
	raw json.RawMessage
	err error
}

// Text is a state made of one string, such as a message to classify.
func Text(s string) State {
	raw, err := json.Marshal(s)
	return State{raw: raw, err: err}
}

// Lines is a state made of an array of strings, such as the messages of a
// conversation, one per item.
func Lines(items ...string) State {
	if items == nil {
		items = []string{}
	}
	raw, err := json.Marshal(items)
	return State{raw: raw, err: err}
}

// Object is a state made of any value that encodes to a JSON object or
// array, for example a struct with JSON tags or a map. Any other value (a
// bare number, a boolean, null) makes [Client.Decide] fail with
// [ErrInvalidState], as does a value that cannot be encoded.
func Object(v any) State {
	raw, err := json.Marshal(v)
	if err == nil && (len(raw) == 0 || (raw[0] != '{' && raw[0] != '[')) {
		err = fmt.Errorf("%w: encodes to %.20s", errNotContainer, raw)
	}
	return State{raw: raw, err: err}
}

// MarshalJSON returns the encoded state; the zero State encodes as null.
func (s State) MarshalJSON() ([]byte, error) {
	if s.raw == nil {
		return []byte("null"), nil
	}
	return s.raw, nil
}

func (s State) validate() error {
	switch {
	case s.err != nil:
		return fmt.Errorf("%w: %w", ErrInvalidState, s.err)
	case len(s.raw) == 0:
		return fmt.Errorf("%w: empty", ErrInvalidState)
	}
	return nil
}
