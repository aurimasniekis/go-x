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
	"slices"

	"github.com/aurimasniekis/go-x/policy/core/internal/document"
)

const maxDocumentBytes = document.MaxBytes

// ParseJSON decodes one policy. Unknown fields, duplicate keys, a second value
// and documents over 1 MiB are refused, and apiVersion and id are required. So
// are null anywhere and an empty "when": to match always, leave the key out.
// Errors wrap ErrInvalidPolicy. Compile does the remaining checks.
func ParseJSON(data []byte) (Policy, error) {
	p, err := parseJSON(data)
	if err != nil {
		tree, found := document.JSONTree(data)
		return Policy{}, document.Locate(err, tree, found, policyShape(), false)
	}
	return p, nil
}

func parseJSON(data []byte) (Policy, error) {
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
	var p Policy
	b, err := document.ToJSON(data)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	} else {
		p, err = parseJSON(b)
	}
	if err != nil {
		tree, found := document.YAMLTree(data)
		return Policy{}, document.Locate(err, tree, found, policyShape(), false)
	}
	return p, nil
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
// pattern matching nothing and a repeated policy ID are errors. [Problems]
// lists what is wrong in every file.
func ParseFS(fsys fs.FS, patterns ...string) ([]Policy, error) {
	policies, _, err := parseFS(fsys, false, patterns)
	return policies, err
}

func parseFS(fsys fs.FS, sources bool, patterns []string) ([]Policy, []*Source, error) {
	if len(patterns) == 0 {
		return nil, nil, fmt.Errorf("%w: no patterns", ErrInvalidPolicy)
	}
	var names []string
	for _, pattern := range patterns {
		m, err := fs.Glob(fsys, pattern)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: pattern %q: %w", ErrInvalidPolicy, pattern, err)
		}
		if len(m) == 0 {
			return nil, nil, fmt.Errorf("%w: pattern %q matches no file", ErrInvalidPolicy, pattern)
		}
		names = append(names, m...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	var (
		first    error // of the first file that cannot be used
		problems []document.Problem
		where    []*Source
	)
	fail := func(name string, err error) {
		if first == nil {
			first = err
		}
		found := Problems(err)
		for _, p := range found {
			p.Document = name
			if len(problems) < MaxProblems {
				problems = append(problems, document.Problem(p))
			}
		}
	}
	seen := map[string]string{}
	out := make([]Policy, 0, len(names))
	for _, name := range names {
		p, source, err := parseFile(fsys, name, sources)
		if err != nil {
			fail(name, fmt.Errorf("%s: %w", name, err))
			if len(problems) >= MaxProblems {
				break
			}
			continue
		}
		if other, ok := seen[p.ID]; ok {
			fail(name, fmt.Errorf("%w: policy %q is in %s and %s", ErrInvalidPolicy, p.ID, other, name))
			continue
		}
		seen[p.ID] = name
		out = append(out, p)
		where = append(where, source)
	}
	if first != nil {
		return nil, nil, &document.Error{Err: first, Problems: problems}
	}
	return out, where, nil
}

func parseFile(fsys fs.FS, name string, sources bool) (p Policy, source *Source, err error) {
	parse, withSource := ParseYAML, ParseYAMLSource
	switch path.Ext(name) {
	case ".json":
		parse, withSource = ParseJSON, ParseJSONSource
	case ".yaml", ".yml":
	default:
		return Policy{}, nil, fmt.Errorf("%w: unknown file type", ErrInvalidPolicy)
	}
	f, err := fsys.Open(name)
	if err != nil {
		return Policy{}, nil, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("%w: %w", ErrInvalidPolicy, cerr)
		}
	}()
	data, err := io.ReadAll(io.LimitReader(f, maxDocumentBytes+1))
	if err != nil {
		return Policy{}, nil, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	if sources {
		return withSource(name, data)
	}
	p, err = parse(data)
	return p, nil, err
}
