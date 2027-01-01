// Package document reads the YAML and JSON files of the policy module under one
// set of strict rules.
package document

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	"go.yaml.in/yaml/v3"
)

// MaxBytes bounds one document.
const MaxBytes = 1 << 20

const maxYAMLDepth = 64

// detail is the text of one particular problem.
type detail string

func (d detail) Error() string { return string(d) }

func problem(format string, args ...any) error { return detail(fmt.Sprintf(format, args...)) }

// Unmarshal decodes one JSON value of at most MaxBytes. Unknown members,
// duplicate keys and a second value are refused. A number decoded into an any
// keeps its text as a json.Number, so that integers stay exact.
func Unmarshal(data []byte, v any) error {
	if len(data) > MaxBytes {
		return problem("document is over %d bytes", MaxBytes)
	}
	numbers := jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, out *any) error {
		if dec.PeekKind() != '0' {
			return errors.ErrUnsupported
		}
		b, err := dec.ReadValue()
		if err != nil {
			return fmt.Errorf("read number: %w", err)
		}
		*out = json.Number(b)
		return nil
	})
	if err := jsonv2.Unmarshal(data, v, jsonv2.RejectUnknownMembers(true), jsonv2.WithUnmarshalers(numbers)); err != nil {
		return fmt.Errorf("read JSON: %w", err)
	}
	return nil
}

// ToJSON converts one YAML document to JSON. It refuses anchors, aliases, merge
// keys, explicit tags, keys that are not strings, and unquoted values JSON would
// read differently, such as dates, octal numbers and infinities.
func ToJSON(data []byte) ([]byte, error) {
	if len(data) > MaxBytes {
		return nil, problem("document is over %d bytes", MaxBytes)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, extra yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("read YAML: %w", err)
	}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, problem("only one YAML document is allowed")
	}
	if len(doc.Content) != 1 {
		return nil, problem("empty YAML document")
	}
	v, err := yamlValue(doc.Content[0], 0)
	if err != nil {
		return nil, err
	}
	b, err := jsonv2.Marshal(v, jsonv2.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("convert YAML: %w", err)
	}
	return b, nil
}

var (
	jsonInt   = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	jsonFloat = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
)

func yamlValue(n *yaml.Node, depth int) (any, error) {
	fail := func(format string, args ...any) (any, error) {
		return nil, problem("line %d: %s", n.Line, fmt.Sprintf(format, args...))
	}
	switch {
	case depth > maxYAMLDepth:
		return fail("nested too deeply")
	case n.Kind == yaml.AliasNode || n.Anchor != "":
		return fail("anchors and aliases are not allowed")
	case n.Style&yaml.TaggedStyle != 0:
		return fail("explicit tags are not allowed")
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Tag == "!!merge" {
				return fail("merge keys are not allowed")
			}
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Anchor != "" || k.Style&yaml.TaggedStyle != 0 {
				return nil, problem("line %d: keys must be strings", k.Line)
			}
			if _, dup := m[k.Value]; dup {
				return nil, problem("line %d: duplicate key %q", k.Line, k.Value)
			}
			v, err := yamlValue(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			m[k.Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		list := make([]any, len(n.Content))
		for i, c := range n.Content {
			v, err := yamlValue(c, depth+1)
			if err != nil {
				return nil, err
			}
			list[i] = v
		}
		return list, nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str":
			return n.Value, nil
		case "!!null":
			var null any
			return null, nil
		case "!!bool":
			b, err := strconv.ParseBool(n.Value)
			if err != nil {
				return fail("write true or false, or quote the value")
			}
			return b, nil
		case "!!int":
			i, err := strconv.ParseInt(n.Value, 10, 64)
			if err != nil || !jsonInt.MatchString(n.Value) {
				return fail("number %s is not a plain decimal integer in range; quote it if it is text", n.Value)
			}
			return i, nil
		case "!!float":
			f, err := strconv.ParseFloat(n.Value, 64)
			if err != nil || !jsonFloat.MatchString(n.Value) {
				return fail("%s is not a plain finite number; quote it if it is text", n.Value)
			}
			return f, nil
		}
		return fail("%s would be read as %s; quote it", n.Value, n.Tag)
	default:
		return fail("unsupported YAML")
	}
}
