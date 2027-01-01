// Package exprvm is the binding to the expression library. It accepts a
// restricted subset of the language, checks it against a description of the
// input, bounds its cost and rewrites every access that could silently yield
// nothing into one that fails.
package exprvm

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"sort"
	"time"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/builtin"
	"github.com/expr-lang/expr/checker"
	"github.com/expr-lang/expr/compiler"
	"github.com/expr-lang/expr/conf"
	"github.com/expr-lang/expr/file"
	"github.com/expr-lang/expr/parser"
	"github.com/expr-lang/expr/patcher"
	"github.com/expr-lang/expr/types"
	"github.com/expr-lang/expr/vm"
	"github.com/expr-lang/expr/vm/runtime"
)

// Kind is the static kind of a value.
type Kind uint8

// The kinds of a [Type]. The zero Kind is Any.
const (
	Any Kind = iota
	Object
	List
	String
	Int
	Float
	Bool
	Time
	duration // only ever the result of an expression
)

func (k Kind) String() string {
	switch k {
	case Object:
		return "object"
	case List:
		return "list"
	case String:
		return "string"
	case Int:
		return "int"
	case Float:
		return "float"
	case Bool:
		return "bool"
	case Time:
		return "time"
	case duration:
		return "duration"
	default:
		return "any"
	}
}

// Type describes a value. A nil *Type means any.
type Type struct {
	Kind   Kind
	Fields map[string]*Field // Object: declared fields
	Open   bool              // Object: undeclared keys are allowed
	Elem   *Type             // List: items; open Object: undeclared values
	// MaxItems, if set, bounds a List below Limits.Items.
	MaxItems int
}

// Field is a declared member of an object.
type Field struct {
	Type     *Type
	Required bool
}

func (t *Type) kind() Kind {
	if t == nil {
		return Any
	}
	return t.Kind
}

// Func is a function expressions may call. Signature is a func type returning
// exactly one value or a value and an error; Call receives the arguments.
// Weight, if set, gives how many string scans one call costs.
type Func struct {
	Signature reflect.Type
	Call      func(args ...any) (any, error)
	Weight    func(literals []*string) int64
}

// Limits bounds one expression.
type Limits struct {
	Bytes  int // source length
	Nodes  int // syntax tree nodes
	Depth  int // nested predicates
	Items  int // longest list in the input
	String int // longest string in the input, in bytes
	Input  int // most bytes in the input
	// Compare is how many values the comparisons of lists, objects and unknown
	// values may visit in one evaluation.
	Compare int
}

// Env is everything expressions of one policy can see.
type Env struct {
	Root   *Type // an Object; its fields are the variables
	Params *Type // an Object, the "params" variable
	Funcs  map[string]Func
	Limits Limits
}

// Names of the variables the engine itself provides, and the reserved ones.
const (
	NowName    = "now"
	ParamsName = "params"
	rootName   = "__root"
	memberName = "__member"
	guardName  = "__guard"
	meterName  = "__meter"

	presentName = "__present"
	equalName   = "__equal"
	measureName = "__measure"
	scalarName  = "__scalar"
	inName      = "__in"
	addName     = "__add"
	subName     = "__sub"
	mulName     = "__mul"
	negName     = "__neg"
	absName     = "__abs"
	intName     = "__int"
	floatName   = "__float"
)

// internals are the functions the walker puts into the tree.
func internals() map[string]*builtin.Function {
	unary := reflect.TypeOf((func(any) any)(nil))
	binary := reflect.TypeOf((func(any, any) any)(nil))
	def := func(name string, sig reflect.Type, fn func(args ...any) (any, error)) *builtin.Function {
		return &builtin.Function{Name: name, Func: fn, Types: []reflect.Type{sig}}
	}
	out := map[string]*builtin.Function{}
	for _, f := range []*builtin.Function{
		def(memberName, reflect.TypeOf((func(any, any, string) any)(nil)), member),
		def(guardName, unary, guard),
		def(presentName, reflect.TypeOf((func(any, string) any)(nil)), present),
		def(equalName, reflect.TypeOf((func(any, any, any) bool)(nil)), equalCall),
		def(inName, reflect.TypeOf((func(any, any, any) bool)(nil)), inCall),
		def(measureName, reflect.TypeOf((func(any, any) any)(nil)), measureCall),
		def(scalarName, unary, single),
		def(addName, binary, checkedOp(runtime.Add, addInts)),
		def(subName, binary, checkedOp(runtime.Subtract, subInts)),
		def(mulName, binary, checkedOp(runtime.Multiply, mulInts)),
		def(negName, unary, negate),
		def(absName, unary, absolute),
		def(intName, unary, toInt),
		def(floatName, unary, toFloat),
	} {
		out[f.Name] = f
	}
	return out
}

// Result is what an expression must produce.
type Result uint8

// The result requirements of [Compile].
const (
	AnyResult Result = iota
	BoolResult
)

// Program is a compiled expression. It is safe for concurrent use.
type Program struct {
	program *vm.Program
	// Cost is the static upper bound of the steps one run takes.
	Cost    int64
	compare int
	// Reads lists the attribute paths the expression reads.
	Reads [][]string
}

// RunError is a failed run. It carries positions and attribute names from the
// source, never values.
type RunError struct {
	Line, Column int
	Missing      string // the attribute that was absent, if that was the cause
}

// Error implements the error interface.
func (e *RunError) Error() string {
	if e.Missing != "" {
		return fmt.Sprintf("%d:%d: missing attribute %s", e.Line, e.Column, e.Missing)
	}
	return fmt.Sprintf("%d:%d: evaluation failed", e.Line, e.Column)
}

type missingError struct{ path string }

func (e missingError) Error() string { return "missing attribute " + e.path }

var errNotContainer = errors.New("value has no members")

// Position returns the line and column, both from 1, that an error of Compile
// has within its source, and its message without the quoted source.
func Position(err error) (line, column int, message string, ok bool) {
	fe, ok := errors.AsType[*file.Error](err)
	if !ok {
		return 0, 0, "", false
	}
	return fe.Line, fe.Column + 1, fe.Message, true
}

// arity reports whether a built-in function may be called, and its fixed
// argument count (0: checked by the library).
func arity(name string) (int, bool) {
	switch name {
	case "all", "any", "none", "one", "count", "min", "max":
		return 0, true
	case "len", "lower", "upper", "trim", "abs", "int", "float", "string", "duration", "date":
		return 1, true
	case "hasPrefix", "hasSuffix":
		return 2, true
	default:
		return 0, false
	}
}

// Builtin describes a built-in function for authors.
type Builtin struct{ Name, Signature, Doc string }

// Builtins lists the functions IsBuiltin reports, by name.
func Builtins() []Builtin {
	const predicate = "(list, predicate) "
	return []Builtin{
		{"abs", "abs(int | float) int | float", "the absolute value"},
		{"all", "all" + predicate + "bool", "whether the predicate holds for every item; # is the item"},
		{"any", "any" + predicate + "bool", "whether the predicate holds for some item; # is the item"},
		{"count", "count(list, predicate?) int", "how many items the predicate holds for, or how many are true"},
		{"date", "date(string) time", "the time a text means, in UTC unless it says otherwise"},
		{"duration", "duration(string) duration", "a length of time such as 1h30m"},
		{"float", "float(int | float | string) float", "the value as a float"},
		{"hasPrefix", "hasPrefix(string, string) bool", "whether the first text starts with the second"},
		{"hasSuffix", "hasSuffix(string, string) bool", "whether the first text ends with the second"},
		{"int", "int(int | float | string) int", "the value as an int"},
		{"len", "len(string | list | object) int", "the characters of a text, or the items or members"},
		{"lower", "lower(string) string", "the text in lower case"},
		{"max", "max(list | value, ...) int | float", "the largest value"},
		{"min", "min(list | value, ...) int | float", "the smallest value"},
		{"none", "none" + predicate + "bool", "whether the predicate holds for no item"},
		{"one", "one" + predicate + "bool", "whether the predicate holds for exactly one item"},
		{"string", "string(value) string", "a single value as text"},
		{"trim", "trim(string) string", "the text without leading and trailing space"},
		{"upper", "upper(string) string", "the text in upper case"},
	}
}

// IsBuiltin reports whether name is a built-in function expressions may call.
func IsBuiltin(name string) bool {
	_, ok := arity(name)
	return ok
}

func config(env Env) *conf.Config {
	c := conf.CreateNew()
	vars := types.Map{NowName: types.TypeOf(time.Time{}), rootName: types.Any, meterName: types.Any}
	if env.Root != nil {
		for name, f := range env.Root.Fields {
			vars[name] = exprType(f.Type)
		}
		if env.Root.Open {
			vars[types.Extra] = types.Any
		}
	}
	vars[ParamsName] = exprType(env.Params)
	c.WithEnv(vars)
	for name := range c.Builtins {
		if !IsBuiltin(name) {
			c.Disabled[name] = true
			delete(c.Builtins, name)
		}
	}
	c.Disabled["$env"] = true
	// The walker enforces the limit on the source; the calls it adds to the
	// tree are nodes too.
	c.MaxNodes = uint(env.Limits.Nodes) * 8
	c.Optimize = false
	for name, fn := range env.Funcs {
		c.Functions[name] = &builtin.Function{Name: name, Func: fn.Call, Types: []reflect.Type{fn.Signature}}
	}
	maps.Copy(c.Functions, internals())
	return c
}

func exprType(t *Type) types.Type {
	switch t.kind() {
	case Object:
		m := types.Map{}
		for name, f := range t.Fields {
			m[name] = exprType(f.Type)
		}
		if t.Open {
			m[types.Extra] = types.Any
		}
		return m
	case List:
		return types.Array(exprType(t.Elem))
	case String:
		return types.String
	case Int:
		return types.Int
	case Float:
		return types.Float64
	case Bool:
		return types.Bool
	case Time:
		return types.TypeOf(time.Time{})
	default:
		return types.Any
	}
}

// member is the checked form of obj.key and obj[key].
func member(args ...any) (any, error) {
	path, _ := args[2].(string)
	switch obj := args[0].(type) {
	case map[string]any:
		key, ok := args[1].(string)
		if !ok {
			return nil, errNotContainer
		}
		v, ok := obj[key]
		if !ok || v == nil {
			return nil, missingError{path}
		}
		return v, nil
	case []any:
		i, ok := args[1].(int)
		if !ok {
			return nil, errNotContainer
		}
		if i < 0 {
			i += len(obj)
		}
		if i < 0 || i >= len(obj) {
			return nil, missingError{path}
		}
		return obj[i], nil
	case nil:
		return nil, missingError{path}
	default:
		return nil, errNotContainer
	}
}

// guard lets only plain containers reach an optional access, so that no method
// of any value is reachable.
func guard(args ...any) (any, error) {
	switch args[0].(type) {
	case nil, map[string]any, []any:
		return args[0], nil
	default:
		return nil, errNotContainer
	}
}

// Compile checks and compiles one expression. Its errors describe the source
// and carry no input.
func Compile(source string, env Env, want Result) (p *Program, err error) {
	// The library's front end is not guaranteed free of panics on odd input.
	defer func() {
		if recover() != nil {
			p, err = nil, &posError{msg: "the expression cannot be compiled"}
		}
	}()
	if len(source) > env.Limits.Bytes {
		return nil, &posError{msg: fmt.Sprintf("expression is %d bytes, the limit is %d", len(source), env.Limits.Bytes)}
	}
	cfg := config(env)
	tree, err := parser.ParseWithConfig(source, cfg)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	// The restrictions come first, for their clearer messages.
	w := &walker{env: env, reads: map[string][]string{}}
	res, err := w.walk(&tree.Node, scope{mult: 1})
	if err != nil {
		if pe, ok := errors.AsType[*posError](err); ok {
			return nil, fmt.Errorf("%w", (&file.Error{Location: pe.loc, Message: pe.msg}).Bind(tree.Source))
		}
		return nil, err
	}
	w.use(res)
	if k := res.typ.kind(); want == BoolResult && k != Bool && k != Any {
		return nil, &posError{msg: fmt.Sprintf("the condition is %s, not bool", k)}
	}

	// Type errors come from the untouched source, where every type is known.
	plain, err := parser.ParseWithConfig(source, config(env))
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if _, err := checker.Check(plain, config(env)); err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	// date() uses the local time zone unless told otherwise.
	ast.Walk(&tree.Node, patcher.WithTimezone{Location: time.UTC})
	if _, err := checker.Check(tree, cfg); err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	prog, err := compiler.Compile(tree, cfg)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	return &Program{program: prog, Cost: w.cost, compare: env.Limits.Compare, Reads: w.paths()}, nil
}

// Variables builds the map [Program.Run] takes from the converted input. One
// map serves one evaluation and counts its comparisons, so it is not safe for
// concurrent use.
func Variables(input, params map[string]any, now time.Time) map[string]any {
	vars := make(map[string]any, len(input)+4)
	maps.Copy(vars, input)
	vars[NowName] = now
	vars[ParamsName] = params
	vars[rootName] = input
	vars[meterName] = &meter{}
	return vars
}

// Run evaluates the program. Its only error type is *RunError.
func (p *Program) Run(vars map[string]any) (out any, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, &RunError{}
		}
	}()
	// The first expression of an evaluation sets its comparison budget.
	if m, ok := vars[meterName].(*meter); ok && !m.set {
		m.set, m.left = true, p.compare
	}
	machine := vm.VM{MemoryBudget: conf.DefaultMemoryBudget}
	out, err = machine.Run(p.program, vars)
	if err == nil {
		return out, nil
	}
	re := &RunError{}
	if fe, ok := errors.AsType[*file.Error](err); ok {
		re.Line, re.Column = fe.Line, fe.Column+1
	}
	if me, ok := errors.AsType[missingError](err); ok {
		re.Missing = me.path
	}
	return nil, re
}

// maxCost saturates the cost arithmetic.
const maxCost = math.MaxInt64 / 4

func mul(a, b int64) int64 {
	if b != 0 && a > maxCost/b {
		return maxCost
	}
	return a * b
}

func sortedPaths(m map[string][]string) [][]string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([][]string, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}
