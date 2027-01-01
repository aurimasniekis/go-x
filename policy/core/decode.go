package policy

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"

	"go.yaml.in/yaml/v3"
)

const (
	maxDocumentBytes = 1 << 20
	maxYAMLDepth     = 64
)

// ParseJSON decodes one policy. Unknown fields, duplicate keys, a second value
// and documents over 1 MiB are refused, and apiVersion and id are required. So
// are null anywhere and an empty "when": to match always, leave the key out.
// Errors wrap ErrInvalidPolicy. Compile does the remaining checks.
func ParseJSON(data []byte) (Policy, error) {
	if len(data) > maxDocumentBytes {
		return Policy{}, fmt.Errorf("%w: document is over %d bytes", ErrInvalidPolicy, maxDocumentBytes)
	}
	var p Policy
	if err := json.Unmarshal(data, &p, json.RejectUnknownMembers(true)); err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	if err := refuseBlank(data); err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	if p.APIVersion != APIVersion {
		return Policy{}, fmt.Errorf("%w: apiVersion must be %q", ErrInvalidPolicy, APIVersion)
	}
	if p.ID == "" {
		return Policy{}, fmt.Errorf("%w: id is required", ErrInvalidPolicy)
	}
	return p, nil
}

// ParseYAML is ParseJSON for one YAML document. It also refuses anchors,
// aliases, merge keys, explicit tags, keys that are not strings, and unquoted
// values JSON would read differently, such as dates, octal numbers and
// infinities.
func ParseYAML(data []byte) (Policy, error) {
	b, err := yamlToJSON(data)
	if err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	return ParseJSON(b)
}

// refuseBlank refuses what would read as "not written" although it was: a
// null, and an empty condition, which would make its rule match always.
func refuseBlank(data []byte) error {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		token, err := dec.ReadToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read JSON: %w", err)
		}
		if token.Kind() == 'n' {
			return problem("%s is null; leave the key out", dec.StackPointer())
		}
	}
	var conditions struct {
		Rules []struct {
			When *string `json:"when"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(data, &conditions); err != nil {
		return fmt.Errorf("read JSON: %w", err)
	}
	for i, r := range conditions.Rules {
		if r.When != nil && *r.When == "" {
			return problem("rule %d has an empty when; leave the key out to match always", i+1)
		}
	}
	return nil
}

// ParseFS reads the policies in the files matching the fs.Glob patterns, which
// must end in .json, .yaml or .yml. It returns them in file name order. A
// pattern matching nothing and a repeated policy ID are errors.
func ParseFS(fsys fs.FS, patterns ...string) ([]Policy, error) {
	if len(patterns) == 0 {
		return nil, fmt.Errorf("%w: no patterns", ErrInvalidPolicy)
	}
	var names []string
	for _, pattern := range patterns {
		m, err := fs.Glob(fsys, pattern)
		if err != nil {
			return nil, fmt.Errorf("%w: pattern %q: %w", ErrInvalidPolicy, pattern, err)
		}
		if len(m) == 0 {
			return nil, fmt.Errorf("%w: pattern %q matches no file", ErrInvalidPolicy, pattern)
		}
		names = append(names, m...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	seen := map[string]string{}
	out := make([]Policy, 0, len(names))
	for _, name := range names {
		p, err := parseFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if other, ok := seen[p.ID]; ok {
			return nil, fmt.Errorf("%w: policy %q is in %s and %s", ErrInvalidPolicy, p.ID, other, name)
		}
		seen[p.ID] = name
		out = append(out, p)
	}
	return out, nil
}

func parseFile(fsys fs.FS, name string) (p Policy, err error) {
	parse := ParseYAML
	switch path.Ext(name) {
	case ".json":
		parse = ParseJSON
	case ".yaml", ".yml":
	default:
		return Policy{}, fmt.Errorf("%w: unknown file type", ErrInvalidPolicy)
	}
	f, err := fsys.Open(name)
	if err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("%w: %w", ErrInvalidPolicy, cerr)
		}
	}()
	data, err := io.ReadAll(io.LimitReader(f, maxDocumentBytes+1))
	if err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	return parse(data)
}

func yamlToJSON(data []byte) ([]byte, error) {
	if len(data) > maxDocumentBytes {
		return nil, problem("document is over %d bytes", maxDocumentBytes)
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
	b, err := json.Marshal(v)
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
