package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/internal/document"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

// setVersion is the version of the set file format.
const setVersion = "policy/set/v1"

var errFile = errors.New("invalid file")

// setFile says what an application would say in code: the vocabulary, the
// schema and the layers.
type setFile struct {
	APIVersion  string                    `json:"apiVersion"`
	Schema      string                    `json:"schema,omitempty"` // path of the input schema
	Dynamic     bool                      `json:"dynamic,omitzero"` // no schema
	Functions   []string                  `json:"functions,omitempty"`
	Obligations map[string]obligationDecl `json:"obligations,omitempty"`
	Results     map[string]resultDecl     `json:"results,omitempty"`
	Limits      limits                    `json:"limits,omitzero"`
	Layers      []layerDecl               `json:"layers"`
}

type obligationDecl struct {
	Merge      string         `json:"merge"`
	Parameters *policy.Schema `json:"parameters,omitempty"`
}

type resultDecl struct {
	Parameters *policy.Schema `json:"parameters,omitempty"`
}

type layerDecl struct {
	Name     string      `json:"name"`
	Mode     policy.Mode `json:"mode"`
	Policies []string    `json:"policies"` // patterns of fs.Glob
}

// limits is policy.Limits as written in a set file.
type limits struct {
	MaxExpressionBytes int `json:"max_expression_bytes,omitzero"`
	MaxExpressionNodes int `json:"max_expression_nodes,omitzero"`
	MaxRules           int `json:"max_rules,omitzero"`
	MaxSetBytes        int `json:"max_set_bytes,omitzero"`
	MaxSteps           int `json:"max_steps,omitzero"`
	MaxDepth           int `json:"max_depth,omitzero"`
	MaxItems           int `json:"max_items,omitzero"`
	MaxInputDepth      int `json:"max_input_depth,omitzero"`
	MaxString          int `json:"max_string,omitzero"`
	MaxInputBytes      int `json:"max_input_bytes,omitzero"`
}

// readFile reads at most one document.
func readFile(name string, stdin io.Reader) (data []byte, err error) {
	r := stdin
	if name != "-" {
		f, err := os.Open(filepath.Clean(name)) //nolint:gosec // the file the user of the command names
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errFile, err)
		}
		defer func() {
			if cerr := f.Close(); cerr != nil && err == nil {
				err = fmt.Errorf("%w: %w", errFile, cerr)
			}
		}()
		r = f
	}
	data, err = io.ReadAll(io.LimitReader(r, document.MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errFile, name, err)
	}
	if len(data) > document.MaxBytes {
		return nil, fmt.Errorf("%w: %s is over %d bytes", errFile, name, document.MaxBytes)
	}
	return data, nil
}

// toJSON converts a file by its name: .json is kept, anything else is YAML.
func toJSON(name string, data []byte) ([]byte, error) {
	if path.Ext(name) == ".json" {
		return data, nil
	}
	b, err := document.ToJSON(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errFile, name, err)
	}
	return b, nil
}

func readDocument(name string, stdin io.Reader, v any) error {
	data, err := readFile(name, stdin)
	if err != nil {
		return err
	}
	if data, err = toJSON(name, data); err != nil {
		return err
	}
	if err := document.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %s: %w", errFile, name, err)
	}
	return nil
}

// load reads a set file and compiles what it names. Paths in it are relative to
// its directory and cannot leave it with "..". Errors that are about the
// contents of a file say where, for policy.Problems.
func load(ctx context.Context, name string) (*policy.Program, error) {
	if name == "-" {
		return nil, fmt.Errorf("%w: a set is read from a file, not from standard input", errUsage)
	}
	s, tree, err := readSet(name)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(name)
	files := os.DirFS(dir)
	schema, err := s.schema(dir, files)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	engine, err := s.engine()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(s.Layers) == 0 {
		return nil, fmt.Errorf("%w: %s: a set needs at least one layer", errFile, name)
	}
	set := policy.Set{Layers: make([]policy.Layer, len(s.Layers))}
	var (
		sources  []*policy.Source
		first    error // of the first layer that cannot be read
		problems []document.Problem
	)
	for i, l := range s.Layers {
		policies, from, err := policy.ParseFSSources(files, l.Policies...)
		if err != nil {
			for _, p := range policy.Problems(err) {
				if p.Document != "" {
					p.Document = filepath.Join(dir, p.Document)
				} else {
					p.Document = name
				}
				if len(problems) < policy.MaxProblems {
					problems = append(problems, document.Problem(p))
				}
			}
			if first == nil {
				first = fmt.Errorf("%s: layer %q: %w", name, l.Name, err)
			}
			continue
		}
		sources = append(sources, from...)
		set.Layers[i] = policy.Layer{Name: l.Name, Mode: l.Mode, Policies: policies}
	}
	if first != nil {
		return nil, &document.Error{Err: first, Problems: problems}
	}
	program, err := engine.Compile(ctx, set, schema)
	if err != nil {
		for _, p := range policy.Problems(err, sources...) {
			switch {
			case p.Document != "":
				p.Document = filepath.Join(dir, p.Document)
			case p.Policy == "":
				// A problem of a layer, which the set file declares.
				p.Document = name
				p.Line, p.Column, _ = tree.Find(p.Path)
			default:
				p.Document = name
			}
			problems = append(problems, document.Problem(p))
		}
		return nil, &document.Error{Err: fmt.Errorf("%s: %w", name, err), Problems: problems}
	}
	return program, nil
}

// located attaches to err, about the file name holding data, where it is.
func located(err error, name string, data []byte, shape *document.Shape) error {
	read := document.YAMLTree
	if path.Ext(name) == ".json" {
		read = document.JSONTree
	}
	tree, found := read(data)
	out := document.Locate(err, tree, found, shape, true)
	if e, ok := errors.AsType[*document.Error](out); ok {
		for i := range e.Problems {
			e.Problems[i].Document = name
		}
	}
	return out
}

// readSet reads a set file and where its parts are.
func readSet(name string) (setFile, *document.Tree, error) {
	var s setFile
	data, err := readFile(name, nil)
	if err != nil {
		return s, nil, err
	}
	shape := document.ShapeOf(reflect.TypeFor[setFile](), func(reflect.Type, *document.Shape) {})
	b, err := toJSON(name, data)
	if err == nil {
		if err = document.Unmarshal(b, &s); err != nil {
			err = fmt.Errorf("%w: %s: %w", errFile, name, err)
		} else if s.APIVersion != setVersion {
			err = fmt.Errorf("%w: %s: apiVersion must be %q", errFile, name, setVersion)
			shape.Fields["apiVersion"].Const = setVersion
		}
	}
	if err != nil {
		return s, nil, located(err, name, data, shape)
	}
	read := document.YAMLTree
	if path.Ext(name) == ".json" {
		read = document.JSONTree
	}
	tree, _ := read(data)
	return s, tree, nil
}

func (s *setFile) schema(dir string, files fs.FS) (*policy.Schema, error) {
	switch {
	case s.Dynamic && s.Schema != "":
		return nil, fmt.Errorf("%w: give a schema or dynamic, not both", errFile)
	case s.Dynamic:
		return policy.Dynamic(), nil
	case s.Schema == "":
		return nil, fmt.Errorf("%w: schema is needed, or dynamic: true", errFile)
	}
	f, err := files.Open(path.Clean(strings.TrimPrefix(s.Schema, "./")))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errFile, err)
	}
	data, err := io.ReadAll(io.LimitReader(f, document.MaxBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errFile, s.Schema, err)
	}
	parse := policy.ParseSchema
	if path.Ext(s.Schema) != ".json" {
		parse = policy.ParseSchemaYAML
	}
	schema, err := parse(data)
	if err != nil {
		problems := policy.Problems(err)
		e := &document.Error{Err: fmt.Errorf("%s: %w", s.Schema, err)}
		for _, p := range problems {
			p.Document = filepath.Join(dir, s.Schema)
			e.Problems = append(e.Problems, document.Problem(p))
		}
		return nil, e
	}
	return schema, nil
}

func (s *setFile) engine() (*policy.Engine, error) {
	opts := []policy.Option{policy.WithLimits(policy.Limits(s.Limits))}
	if len(s.Functions) > 0 {
		opts = append(opts, policy.WithStandardFunctions(s.Functions...))
	}
	merges := map[string]policy.Merge{"repeat": policy.Repeat, "single": policy.Single}
	for _, name := range slices.Sorted(maps.Keys(s.Obligations)) {
		d := s.Obligations[name]
		merge, ok := merges[d.Merge]
		if !ok {
			return nil, fmt.Errorf("%w: obligation %q: merge must be repeat or single", errFile, name)
		}
		opts = append(opts, policy.WithObligationType(name, d.Parameters, merge))
	}
	for _, name := range slices.Sorted(maps.Keys(s.Results)) {
		opts = append(opts, policy.WithResultType(name, s.Results[name].Parameters))
	}
	engine, err := policy.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errFile, err)
	}
	return engine, nil
}

// loadCases reads test files as one suite.
func loadCases(names []string, stdin io.Reader) (policytest.Suite, error) {
	var all policytest.Suite
	for _, name := range names {
		data, err := readFile(name, stdin)
		if err != nil {
			return all, err
		}
		parse := policytest.ParseYAML
		if path.Ext(name) == ".json" {
			parse = policytest.ParseJSON
		}
		s, err := parse(data)
		if err != nil {
			return all, fmt.Errorf("%s: %w", name, err)
		}
		all.Cases = append(all.Cases, s.Cases...)
	}
	return all, nil
}
