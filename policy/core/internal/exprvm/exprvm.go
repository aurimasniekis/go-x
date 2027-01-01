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
type Func struct {
	Signature reflect.Type
	Call      func(args ...any) (any, error)
}

// Limits bounds one expression.
type Limits struct {
	Bytes  int // source length
	Nodes  int // syntax tree nodes
	Depth  int // nested predicates
	Items  int // longest list in the input
	String int // longest string in the input, in bytes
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
)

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
	Cost int64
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

// IsBuiltin reports whether name is a built-in function expressions may call.
func IsBuiltin(name string) bool {
	_, ok := arity(name)
	return ok
}

func config(env Env) *conf.Config {
	c := conf.CreateNew()
	vars := types.Map{NowName: types.TypeOf(time.Time{}), rootName: types.Any}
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
	c.MaxNodes = uint(env.Limits.Nodes)
	c.Optimize = false
	for name, fn := range env.Funcs {
		c.Functions[name] = &builtin.Function{Name: name, Func: fn.Call, Types: []reflect.Type{fn.Signature}}
	}
	c.Functions[memberName] = &builtin.Function{
		Name: memberName, Func: member,
		Types: []reflect.Type{reflect.TypeOf((func(any, any, string) any)(nil))},
	}
	c.Functions[guardName] = &builtin.Function{
		Name: guardName, Func: guard,
		Types: []reflect.Type{reflect.TypeOf((func(any) any)(nil))},
	}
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
	return &Program{program: prog, Cost: w.cost, Reads: w.paths()}, nil
}

// Variables builds the map [Program.Run] takes from the converted input.
func Variables(input, params map[string]any, now time.Time) map[string]any {
	vars := make(map[string]any, len(input)+3)
	maps.Copy(vars, input)
	vars[NowName] = now
	vars[ParamsName] = params
	vars[rootName] = input
	return vars
}

// Run evaluates the program. Its only error type is *RunError.
func (p *Program) Run(vars map[string]any) (out any, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, &RunError{}
		}
	}()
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
