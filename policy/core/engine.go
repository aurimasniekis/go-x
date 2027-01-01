package policy

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/exprvm"
)

// Limits bounds policies, expressions and inputs. A zero field takes the
// default in its comment; a negative one makes New fail.
type Limits struct {
	MaxExpressionBytes int // source of one expression; 4096
	MaxExpressionNodes int // syntax nodes of one expression; 500
	MaxRules           int // rules of one policy; 200
	MaxSetBytes        int // canonical form of all policies of a set; 1 MiB
	MaxSteps           int // static cost of a set, and values one evaluation may walk; 2,000,000
	MaxDepth           int // nested predicates; 2
	MaxItems           int // items of a list, members of a map; 1000
	MaxInputDepth      int // nesting of the input; 16
	MaxString          int // bytes of a string; 4096
	MaxInputBytes      int // strings, keys and 8 per value of an input; 1 MiB
}

func (l Limits) withDefaults() (Limits, error) {
	for _, f := range []struct {
		value *int
		def   int
	}{
		{&l.MaxExpressionBytes, 4096},
		{&l.MaxExpressionNodes, 500},
		{&l.MaxRules, 200},
		{&l.MaxSetBytes, 1 << 20},
		{&l.MaxSteps, 2_000_000},
		{&l.MaxDepth, 2},
		{&l.MaxItems, 1000},
		{&l.MaxInputDepth, 16},
		{&l.MaxString, 4096},
		{&l.MaxInputBytes, 1 << 20},
	} {
		if *f.value < 0 || *f.value > 1<<30 {
			return l, fmt.Errorf("%w: limit out of range", ErrInvalidOption)
		}
		if *f.value == 0 {
			*f.value = f.def
		}
	}
	return l, nil
}

// Merge says what several obligations of one type in a decision mean.
type Merge uint8

// The ways to merge. The zero Merge is not valid.
const (
	// Repeat: every obligation applies.
	Repeat Merge = iota + 1
	// Single: identical ones become one; different parameters make the
	// decision indeterminate.
	Single
)

type obligationType struct {
	schema *Schema
	merge  Merge
}

// Evaluation is what an observer learns about one call of Evaluate or Explain.
// It holds no input values.
type Evaluation struct {
	Revision string
	Effect   Effect
	Err      error        // what the call returned
	Failures []*EvalError // failed rules, also those another rule decided over
	Duration time.Duration
}

// Engine compiles sets into programs. It is immutable and safe for concurrent
// use. The zero Engine has no registered types or functions and the default
// limits.
type Engine struct {
	limits      Limits
	clock       func() time.Time
	observer    func(context.Context, Evaluation)
	results     map[string]*Schema
	obligations map[string]obligationType
	funcs       map[string]exprvm.Func
	described   map[string]functionText
}

// Option configures an Engine.
type Option func(*Engine) error

// New returns an Engine. Errors wrap ErrInvalidOption or ErrInvalidSchema.
func New(opts ...Option) (*Engine, error) {
	e := &Engine{}
	for _, opt := range opts {
		if err := opt(e); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// WithLimits changes the limits.
func WithLimits(l Limits) Option {
	return func(e *Engine) error {
		l, err := l.withDefaults()
		e.limits = l
		return err
	}
}

// WithClock sets the source of "now"; the default is time.Now. It also times
// traces and observations.
func WithClock(now func() time.Time) Option {
	return func(e *Engine) error {
		if now == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		e.clock = now
		return nil
	}
}

// WithObserver calls observe once for every Evaluate and Explain, on the
// calling goroutine. It must be safe for concurrent use.
func WithObserver(observe func(context.Context, Evaluation)) Option {
	return func(e *Engine) error {
		e.observer = observe
		return nil
	}
}

var typeName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func parameterSchema(name string, s *Schema) (*Schema, error) {
	if !typeName.MatchString(name) {
		return nil, fmt.Errorf("%w: invalid type name %q", ErrInvalidOption, name)
	}
	if s == nil {
		return &Schema{Type: TypeObject}, nil
	}
	c, err := s.clone(name, 0)
	if err != nil {
		return nil, err
	}
	if c.Type != TypeObject {
		return nil, fmt.Errorf("%w: parameters of %q must be an object", ErrInvalidSchema, name)
	}
	return c, nil
}

// WithResultType registers a type of typed result and the schema of its
// parameters. A nil schema means no parameters.
func WithResultType(name string, schema *Schema) Option {
	return func(e *Engine) error {
		s, err := parameterSchema(name, schema)
		if err != nil {
			return err
		}
		if e.results[name] != nil {
			return fmt.Errorf("%w: result type %q registered twice", ErrInvalidOption, name)
		}
		e.results = with(e.results, name, s)
		return nil
	}
}

// WithObligationType registers an obligation (or advice) type, the schema of
// its parameters and how several of them merge. A nil schema means no
// parameters.
func WithObligationType(name string, schema *Schema, merge Merge) Option {
	return func(e *Engine) error {
		s, err := parameterSchema(name, schema)
		if err != nil {
			return err
		}
		if merge != Repeat && merge != Single {
			return fmt.Errorf("%w: obligation type %q needs Repeat or Single", ErrInvalidOption, name)
		}
		if _, ok := e.obligations[name]; ok {
			return fmt.Errorf("%w: obligation type %q registered twice", ErrInvalidOption, name)
		}
		e.obligations = with(e.obligations, name, obligationType{schema: s, merge: merge})
		return nil
	}
}

func with[V any](m map[string]V, k string, v V) map[string]V {
	out := maps.Clone(m)
	if out == nil {
		out = map[string]V{}
	}
	out[k] = v
	return out
}

// WithFunction makes fn callable from expressions as name. fn is an ordinary
// function returning one value, or a value and an error; its parameters and
// result may be bool, int, int64, float64, string, time.Time, time.Duration,
// any, and slices and string-keyed maps of these. Expressions see every list
// and map as holding any, so their elements are checked when it is called. It must be deterministic,
// bounded in time and memory, safe for concurrent use, and must not change its
// arguments: the engine cannot check or enforce any of this. A panic becomes an
// evaluation error. The text of an error it returns is dropped, because it may
// hold input values. doc describes the function for policy authors.
func WithFunction(name string, fn any, doc string) Option {
	return func(e *Engine) error {
		if !usableName(name) || exprvm.IsBuiltin(name) {
			return fmt.Errorf("%w: %q cannot name a function", ErrInvalidOption, name)
		}
		if _, ok := e.funcs[name]; ok {
			return fmt.Errorf("%w: function %q registered twice", ErrInvalidOption, name)
		}
		if doc == "" {
			return fmt.Errorf("%w: function %q needs a description", ErrInvalidOption, name)
		}
		f, err := e.function(fn)
		if err != nil {
			return fmt.Errorf("%w: function %q: %w", ErrInvalidOption, name, err)
		}
		e.funcs = with(e.funcs, name, f)
		e.described = with(e.described, name, functionText{signature: signatureOf(name, reflect.TypeOf(fn)), doc: doc})
		return nil
	}
}
