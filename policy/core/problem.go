package policy

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strconv"

	"github.com/aurimasniekis/go-x/policy/core/internal/document"
	"github.com/aurimasniekis/go-x/policy/core/internal/exprvm"
)

// MaxProblems is the most problems [Problems] gives for one error.
const MaxProblems = document.MaxProblems

// Problem is one thing wrong with a policy, a set, a schema or a test file,
// and where it is. Its texts are on one line, with invisible characters written
// as escapes, and are cut when very long. Message holds names and positions of
// the document, never values of an input.
type Problem struct {
	// Document is the name of the [Source] the position is in, or what the
	// caller of a parser calls it. It is "" if that is not known.
	Document string `json:"document,omitempty"`
	Layer    string `json:"layer,omitempty"`
	Policy   string `json:"policy,omitempty"`
	Rule     string `json:"rule,omitempty"`
	// Path is a JSON Pointer (RFC 6901) to the place within the policy, schema
	// or test file, such as /rules/1/when. Problems of a set as a whole have
	// paths under /layers.
	Path string `json:"path,omitempty"`
	// Line and Column start at 1; 0 means unknown. Column counts Unicode code
	// points, not bytes or UTF-16 code units, and a tab is one: an editor that
	// counts UTF-16 units, as JavaScript does, adds one for every character
	// before the column that is outside the Basic Multilingual Plane, such as
	// an emoji. They are positions in the document that was parsed, unless
	// InExpression. For something that is missing, such as a rule without a
	// result, they are those of the nearest value around it.
	Line   int `json:"line,omitzero"`
	Column int `json:"column,omitzero"`
	// InExpression says that Line and Column are positions within the
	// expression at Path, because its place in a document is not known.
	InExpression bool   `json:"in_expression,omitzero"`
	Message      string `json:"message"`
}

// Source remembers where the parts of one parsed policy document are, so that
// [Problems] can say where a compile error is. It is immutable and safe for
// concurrent use.
type Source struct {
	name   string
	digest string // of the policy as parsed
	tree   *document.Tree
}

// Name returns the name given to the parser.
func (s *Source) Name() string { return s.name }

// ParseJSONSource is ParseJSON that also returns the [Source] of the document.
// name is what [Problem.Document] says about it, such as a file name.
func ParseJSONSource(name string, data []byte) (Policy, *Source, error) {
	return parseSource(name, data, ParseJSON, document.JSONTree)
}

// ParseYAMLSource is ParseYAML that also returns the [Source] of the document.
func ParseYAMLSource(name string, data []byte) (Policy, *Source, error) {
	return parseSource(name, data, ParseYAML, document.YAMLTree)
}

func parseSource(
	name string, data []byte,
	parse func([]byte) (Policy, error),
	tree func([]byte) (*document.Tree, []document.Problem),
) (Policy, *Source, error) {
	p, err := parse(data)
	if err != nil {
		if e, ok := errors.AsType[*document.Error](err); ok {
			for i := range e.Problems {
				e.Problems[i].Document = name
			}
		}
		return Policy{}, nil, err
	}
	s := &Source{name: name}
	// A policy without a canonical form has no positions, and does not compile.
	if s.digest, err = p.Digest(); err == nil {
		s.tree, _ = tree(data)
	}
	return p, s, nil
}

// ParseFSSources is ParseFS that also returns the [Source] of every policy,
// named like its file and in the same order.
func ParseFSSources(fsys fs.FS, patterns ...string) ([]Policy, []*Source, error) {
	return parseFS(fsys, true, patterns)
}

// Problems lists what is wrong according to err: an error of the parsers of
// this package and of policytest, or of Compile. Compile errors get line and
// column from those sources that the policies were parsed from, given in the
// order of the policies in the set: of equal policies, the nth one of the set
// is in the nth equal source. A policy changed after parsing has no position,
// and neither has one of several equal policies unless there is exactly one
// source for each. It returns nil for other errors, such as the ones of
// Evaluate and of a context that ended, and at most MaxProblems.
func Problems(err error, sources ...*Source) []Problem {
	if e, ok := errors.AsType[*document.Error](err); ok {
		out := make([]Problem, 0, len(e.Problems))
		for _, p := range e.Problems {
			out = append(out, Problem(document.Clean(p)))
		}
		return out
	}
	if e, ok := errors.AsType[*CompileError](err); ok {
		all := []*CompileError{e}
		if e.info != nil {
			all = append(all, e.info.rest...)
		}
		var out []Problem
		for _, one := range all {
			if ended(one.Err) {
				continue
			}
			out = append(out, Problem(document.Clean(document.Problem(one.problem(sources)))))
		}
		return out
	}
	if errors.Is(err, ErrInvalidPolicy) || errors.Is(err, ErrInvalidSchema) {
		return []Problem{Problem(document.Clean(document.Problem{Message: err.Error()}))}
	}
	return nil
}

// ended says that err is that of a context, which is not wrong with a policy.
func ended(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// compileInfo is what a CompileError knows about its place.
type compileInfo struct {
	path   string // JSON Pointer
	digest string // of the policy as given to Compile
	index  int    // of the policy among those of the set
	nth    int    // which of the policies with this digest it is, from 0
	of     int    // how many policies of the set have this digest
	rest   []*CompileError
}

func (e *CompileError) problem(sources []*Source) Problem {
	p := Problem{Layer: e.Layer, Policy: e.Policy, Rule: e.Rule}
	if e.Err != nil {
		p.Message = e.Err.Error()
	}
	line, column, message, inExpression := exprvm.Position(e.Err)
	if inExpression {
		p.Message = message
	}
	var found *Source
	if e.info != nil {
		p.Path = e.info.path
		found = e.info.source(sources)
	}
	if found != nil {
		p.Document = found.name
		var node *document.Node
		p.Line, p.Column, node = found.tree.Find(p.Path)
		if inExpression {
			if l, c, ok := found.tree.InString(node, line, column); ok {
				p.Line, p.Column = l, c
				return p
			}
		}
	}
	if inExpression {
		p.Line, p.Column, p.InExpression = line, column, true
	}
	return p
}

// source is the source of the policy, or nil if that is not certain.
func (i *compileInfo) source(sources []*Source) *Source {
	var equal []*Source
	for _, s := range sources {
		if s != nil && i.digest != "" && s.digest == i.digest {
			equal = append(equal, s)
		}
	}
	if len(equal) == 0 || len(equal) != i.of {
		return nil
	}
	return equal[i.nth]
}

// DocumentSchema returns the JSON Schema (2020-12) of one policy document,
// policy/v1, for editors. It is derived from [Policy]. It cannot express that
// the ids of rules are unique, which results go with which strategy, what the
// registered types and their parameters are, whether an expression compiles,
// or the limits of an engine; only Compile checks those. Below params and
// parameters it refuses a null member only directly under them.
func DocumentSchema() []byte {
	out := policyShape().JSONSchema(false)
	out["$schema"] = jsonSchemaDialect
	out["title"] = APIVersion
	return marshalSchema(out)
}

const jsonSchemaDialect = "https://json-schema.org/draft/2020-12/schema"

func marshalSchema(v map[string]any) []byte {
	// Maps of strings, numbers and booleans always encode.
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return nil
	}
	return b
}

// policyShape is the shape of a policy document.
func policyShape() *document.Shape {
	effects := []string{EffectNone.String(), EffectAllow.String(), EffectRequireApproval.String(), EffectDeny.String()}
	return document.ShapeOf(reflect.TypeFor[Policy](), func(t reflect.Type, s *document.Shape) {
		describe := func(texts map[string]string) {
			for name, text := range texts {
				if f := s.Fields[name]; f != nil {
					f.Description = text
				}
			}
		}
		switch t {
		case reflect.TypeFor[Policy]():
			s.Required = []string{"apiVersion", "id"}
			s.Fields["apiVersion"].Const = APIVersion
			s.Fields["id"].Pattern, s.Fields["id"].NonEmpty = typeName.String(), true
			// "" is the default, as an absent strategy is.
			for _, v := range []Strategy{DenyOverrides, AllowOverrides, FirstApplicable, HighestPriority, CollectAll, ""} {
				s.Fields["strategy"].Enum = append(s.Fields["strategy"].Enum, string(v))
			}
			describe(map[string]string{
				"apiVersion": "the version of the policy format", "id": "unique in a set",
				"name": "a name for people", "description": "what the policy is for",
				"version": "a version of the author's choice", "labels": "labels of the author's choice",
				"disabled": "compiled, then skipped", "strategy": "how the rules combine; deny_overrides if absent",
				"params": "constants, visible as params.<name>", "rules": "the rules",
				"default": "applies when no rule matched",
			})
		case reflect.TypeFor[Rule]():
			s.Required = []string{"id"}
			s.Fields["id"].Pattern, s.Fields["id"].NonEmpty = typeName.String(), true
			s.Fields["when"].NonEmpty = true
			describe(map[string]string{
				"id": "unique in the policy", "description": "what the rule is for",
				"priority": "only with highest_priority", "disabled": "compiled, then skipped",
				"when": "a bool expression; without it the rule always matches", "result": "what a match gives",
			})
		case reflect.TypeFor[RuleResult]():
			s.Fields["effect"].Enum, s.Fields["effect"].NonEmpty = effects, true
			describe(map[string]string{
				"effect": "the authorization effect", "reason": "fixed text, shown in decisions",
				"type":       "a registered result type, instead of an effect",
				"parameters": "parameters of the result type", "compute": "parameter name to expression",
				"obligations": "what the enforcer must carry out", "advice": "what the enforcer may ignore",
			})
		case reflect.TypeFor[Obligation]():
			s.Required = []string{"type"}
			describe(map[string]string{"type": "a registered obligation type", "parameters": "its parameters"})
		}
	})
}

// schemaShape is the shape of the JSON form of a Schema.
func schemaShape() *document.Shape {
	return document.ShapeOf(reflect.TypeFor[Schema](), func(_ reflect.Type, s *document.Shape) {
		for _, v := range []Type{TypeAny, TypeObject, TypeList, TypeString, TypeInt, TypeFloat, TypeBool, TypeTime} {
			s.Fields["type"].Enum = append(s.Fields["type"].Enum, string(v))
		}
	})
}

// ParseSchemaYAML is ParseSchema for one YAML document, with the restrictions
// of ParseYAML. Its problems have the positions of that document.
func ParseSchemaYAML(data []byte) (*Schema, error) {
	b, err := document.ToJSON(data)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrInvalidSchema, err)
	}
	var s *Schema
	if err == nil {
		s, err = decodeSchema(b)
	}
	if err != nil {
		tree, found := document.YAMLTree(data)
		return nil, invalidSchema(err, tree, found, b)
	}
	return s, nil
}

func decodeSchema(data []byte) (*Schema, error) {
	var s Schema
	if err := json.Unmarshal(data, &s, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSchema, err)
	}
	return s.clone("schema", 0)
}

// invalidSchema is positioned for a schema: a document of the right shape has its
// problems where the members contradict each other.
func invalidSchema(err error, tree *document.Tree, found []document.Problem, data []byte) error {
	if len(found) == 0 && len(tree.Check(schemaShape(), false)) == 0 {
		var s Schema
		if data != nil && json.Unmarshal(data, &s) == nil {
			s.each(nil, 0, func(at *document.Place, message string) bool {
				p := document.Problem{Path: at.Pointer(), Message: message}
				p.Line, p.Column, _ = tree.Find(p.Path)
				found = append(found, p)
				return len(found) < MaxProblems
			})
		}
	}
	return document.Locate(err, tree, found, schemaShape(), false)
}

// each reports the schemas clone would refuse, until report returns false.
func (s *Schema) each(at *document.Place, depth int, report func(*document.Place, string) bool) bool {
	if message := s.wrong(depth); message != "" && !report(at, message) {
		return false
	}
	if s == nil || depth > maxSchemaDepth {
		return true
	}
	names := make([]string, 0, len(s.Fields))
	for name := range s.Fields {
		names = append(names, name)
	}
	slices.Sort(names)
	fields := at.Member("fields")
	for _, name := range names {
		field := fields.Member(name)
		if !s.Fields[name].each(&field, depth+1, report) {
			return false
		}
	}
	if s.Items == nil {
		return true
	}
	items := at.Member("items")
	return s.Items.each(&items, depth+1, report)
}

// pointerIndex appends an index to a JSON Pointer.
func pointerIndex(base string, i int) string { return base + "/" + strconv.Itoa(i) }
