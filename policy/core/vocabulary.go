package policy

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/exprvm"
)

// Vocabulary is what the expressions of a policy may use, for completion in an
// editor. It holds declarations only: no values of parameters or inputs.
type Vocabulary struct {
	// Attributes are the declared parts of the input, and now.
	Attributes []VocabularyAttribute `json:"attributes"`
	// Open says that the input may have members that are not declared.
	Open bool `json:"open,omitzero"`
	// Parameters are those each policy declares in params.
	Parameters []Parameters `json:"parameters,omitempty"`
	// Functions are the built-in and the registered ones, by name.
	Functions   []Function     `json:"functions"`
	Obligations []DeclaredType `json:"obligations,omitempty"`
	Results     []DeclaredType `json:"results,omitempty"`
}

// VocabularyAttribute is a value an expression can read.
type VocabularyAttribute struct {
	// Name is how the value is written: subject.team, or subject["a b"]. In
	// groups[].name the [] stands for an item of the list, which an expression
	// reaches as # in a predicate or by index; labels.* stands for an
	// undeclared member of an open object.
	Name string `json:"name"`
	Type Type   `json:"type"`
	// Required says that it is there whenever what holds it is. Read others
	// with ?. and ??.
	Required    bool   `json:"required,omitzero"`
	Sensitive   bool   `json:"sensitive,omitzero"`
	Open        bool   `json:"open,omitzero"` // an object with other members too
	MaxLength   int    `json:"max_length,omitzero"`
	MaxItems    int    `json:"max_items,omitzero"`
	Description string `json:"description,omitempty"`
}

// Parameters are the params of one policy, visible to it only.
type Parameters struct {
	Policy     string                `json:"policy"`
	Attributes []VocabularyAttribute `json:"attributes"`
}

// Function is a function expressions may call. The operators of the language
// are not listed.
type Function struct {
	Name        string `json:"name"`
	Signature   string `json:"signature"` // such as glob(string, string) bool
	Description string `json:"description"`
	Builtin     bool   `json:"builtin,omitzero"`
}

// DeclaredType is a registered obligation or result type.
type DeclaredType struct {
	Type  string `json:"type"`
	Merge string `json:"merge,omitempty"` // "repeat" or "single", obligations only
	// Parameters is the JSON Schema of the parameters, as Schema.JSONSchema
	// writes it.
	Parameters jsontext.Value `json:"parameters"`
}

const maxParameterDepth = 32

// DefaultMaxVocabularyBytes is the bound of [Engine.Vocabulary] when its
// maxBytes is 0.
const DefaultMaxVocabularyBytes = 1 << 20

// vocabularyBudget stops a listing that grows too large or takes too long.
type vocabularyBudget struct {
	ctx       context.Context //nolint:containedctx // lives for one call only
	max, used int
}

// take counts the texts of one entry.
func (b *vocabularyBudget) take(texts ...string) error {
	if err := b.ctx.Err(); err != nil {
		return fmt.Errorf("policy: %w", err)
	}
	for _, t := range texts {
		if len(t) > b.max-b.used {
			return fmt.Errorf("%w: over %d bytes", ErrVocabularyTooLarge, b.max)
		}
		b.used += len(t)
	}
	return nil
}

// Vocabulary lists what an expression may use with this schema: its attributes,
// the functions of the engine, the registered types and the parameters the
// policies declare. The policies need not compile.
//
// A name repeats the names of everything around its value, so the listing can
// be far larger than the schema. maxBytes bounds the bytes of all its names,
// types, descriptions, signatures and parameter schemas together; 0 means
// DefaultMaxVocabularyBytes. Errors wrap ErrVocabularyTooLarge beyond it,
// ErrInvalidOption if it is negative, ErrInvalidSchema, ErrInvalidPolicy for
// parameters JSON cannot hold or that nest deeper than 32, or the error of ctx.
func (e *Engine) Vocabulary(ctx context.Context, schema *Schema, maxBytes int, policies ...Policy) (Vocabulary, error) {
	var out Vocabulary
	switch {
	case maxBytes < 0:
		return out, fmt.Errorf("%w: maxBytes is negative", ErrInvalidOption)
	case maxBytes == 0:
		maxBytes = DefaultMaxVocabularyBytes
	}
	budget := &vocabularyBudget{ctx: ctx, max: maxBytes}
	if err := budget.take(); err != nil {
		return out, err
	}
	root, err := schema.clone("schema", 0)
	if err != nil {
		return out, err
	}
	if err := e.root(root); err != nil {
		return out, err
	}
	out.Open = root.Open
	now := VocabularyAttribute{
		Name: exprvm.NowName, Type: TypeTime, Required: true, Description: "the time of the evaluation",
	}
	if err := budget.take(now.Name, string(now.Type), now.Description); err != nil {
		return Vocabulary{}, err
	}
	out.Attributes = []VocabularyAttribute{now}
	for _, name := range slices.Sorted(maps.Keys(root.Fields)) {
		out.Attributes, err = attributes(budget, out.Attributes, name, root.Fields[name], false)
		if err != nil {
			return Vocabulary{}, err
		}
	}
	for i := range policies {
		params, err := parameters(budget, policies[i])
		if err != nil {
			return Vocabulary{}, err
		}
		if params != nil {
			out.Parameters = append(out.Parameters, Parameters{Policy: policies[i].ID, Attributes: params})
		}
	}
	out.Functions = e.functions()
	for _, f := range out.Functions {
		if err := budget.take(f.Name, f.Signature, f.Description); err != nil {
			return Vocabulary{}, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(e.obligations)) {
		t := e.obligations[name]
		merge := "repeat"
		if t.merge == Single {
			merge = "single"
		}
		d, err := declared(budget, name, merge, t.schema)
		if err != nil {
			return Vocabulary{}, err
		}
		out.Obligations = append(out.Obligations, d)
	}
	for _, name := range slices.Sorted(maps.Keys(e.results)) {
		d, err := declared(budget, name, "", e.results[name])
		if err != nil {
			return Vocabulary{}, err
		}
		out.Results = append(out.Results, d)
	}
	return out, nil
}

func declared(budget *vocabularyBudget, name, merge string, s *Schema) (DeclaredType, error) {
	b, err := s.JSONSchema()
	if err == nil {
		err = budget.take(name, merge, string(b))
	}
	return DeclaredType{Type: name, Merge: merge, Parameters: b}, err
}

// member is how the member name of base is written.
func member(base, name string) string {
	if identifier.MatchString(name) {
		return base + "." + name
	}
	return base + "[" + strconv.Quote(name) + "]"
}

// attributes appends s, named name, and what it declares. s is cloned, so its
// depth is bounded.
func attributes(
	budget *vocabularyBudget, out []VocabularyAttribute, name string, s *Schema, sensitive bool,
) ([]VocabularyAttribute, error) {
	sensitive = sensitive || s.Sensitive
	if err := budget.take(name, string(s.Type), s.Description); err != nil {
		return nil, err
	}
	out = append(out, VocabularyAttribute{
		Name: name, Type: s.Type, Required: s.Required, Sensitive: sensitive, Open: s.Open,
		MaxLength: s.MaxLength, MaxItems: s.MaxItems, Description: s.Description,
	})
	for _, n := range slices.Sorted(maps.Keys(s.Fields)) {
		var err error
		if out, err = attributes(budget, out, member(name, n), s.Fields[n], sensitive); err != nil {
			return nil, err
		}
	}
	if s.Items == nil {
		return out, nil
	}
	suffix := "[]"
	if s.Type == TypeObject {
		suffix = ".*"
	}
	return attributes(budget, out, name+suffix, s.Items, sensitive)
}

// parameters lists the params of p with their types.
func parameters(budget *vocabularyBudget, p Policy) ([]VocabularyAttribute, error) {
	if len(p.Params) == 0 {
		return nil, nil
	}
	if err := budget.take(p.ID); err != nil {
		return nil, err
	}
	// The copy holds what JSON holds, as the compiled policy would.
	c, _, err := copyPolicy(Policy{Params: p.Params})
	if err != nil {
		return nil, err
	}
	var out []VocabularyAttribute
	var walk func(name string, v any, depth int) error
	walk = func(name string, v any, depth int) error {
		if depth > maxParameterDepth {
			return fmt.Errorf("%w: params nest deeper than %d", ErrInvalidPolicy, maxParameterDepth)
		}
		a := VocabularyAttribute{Name: name, Type: TypeAny, Required: true}
		var object map[string]any
		switch x := v.(type) {
		case string:
			a.Type = TypeString
		case bool:
			a.Type = TypeBool
		case float64:
			a.Type = TypeFloat
			if x == math.Trunc(x) {
				a.Type = TypeInt
			}
		case []any:
			a.Type = TypeList
		case map[string]any:
			a.Type, object = TypeObject, x
		}
		if err := budget.take(a.Name, string(a.Type)); err != nil {
			return err
		}
		out = append(out, a)
		for _, n := range slices.Sorted(maps.Keys(object)) {
			if err := walk(member(name, n), object[n], depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, n := range slices.Sorted(maps.Keys(c.Params)) {
		if err := walk(member(exprvm.ParamsName, n), c.Params[n], 0); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// functions lists the built-in and registered functions by name.
func (e *Engine) functions() []Function {
	var out []Function
	for _, b := range exprvm.Builtins() {
		out = append(out, Function{Name: b.Name, Signature: b.Signature, Description: b.Doc, Builtin: true})
	}
	for name, f := range e.described {
		out = append(out, Function{Name: name, Signature: f.signature, Description: f.doc})
	}
	slices.SortFunc(out, func(a, b Function) int { return strings.Compare(a.Name, b.Name) })
	return out
}

type functionText struct{ signature, doc string }

// signatureOf writes the signature of a function WithFunction accepts.
func signatureOf(name string, t reflect.Type) string {
	in := make([]string, t.NumIn())
	for i := range in {
		in[i] = typeText(t.In(i))
	}
	return name + "(" + strings.Join(in, ", ") + ") " + typeText(t.Out(0))
}

// typeText names a parameter type in the words of expressions. supported
// bounds its depth.
func typeText(t reflect.Type) string {
	switch t {
	case timeType():
		return "time"
	case reflect.TypeFor[time.Duration]():
		return "duration"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int64:
		return "int"
	case reflect.Float64:
		return "float"
	case reflect.String:
		return "string"
	case reflect.Slice:
		return "list of " + typeText(t.Elem())
	case reflect.Map:
		return "map of " + typeText(t.Elem())
	default:
		return "any"
	}
}
