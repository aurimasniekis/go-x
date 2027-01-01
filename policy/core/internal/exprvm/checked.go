package exprvm

import (
	"errors"
	"math"
	"reflect"
	"strconv"
	"time"

	"github.com/expr-lang/expr/vm/runtime"
)

// The library wraps integer overflow, converts floats out of range, lets some
// operators answer false for nil and compares values of any size. The walker
// replaces those operations with the functions here.

var (
	errOverflow  = errors.New("integer overflow")
	errNoValue   = errors.New("missing value")
	errTooLarge  = errors.New("the values walked are too large")
	errNumber    = errors.New("not a number in range")
	errNotSingle = errors.New("not a single value")
)

// meter counts the values that comparisons, min, max and function arguments
// visit during one evaluation.
type meter struct {
	left int
	set  bool
}

// measure counts every value in v.
func (m *meter) measure(v any) error {
	m.left--
	switch x := v.(type) {
	case string:
		m.left -= len(x) / 1024
	case []any:
		for _, item := range x {
			if err := m.measure(item); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, item := range x {
			if err := m.measure(item); err != nil {
				return err
			}
		}
	}
	if m.left < 0 {
		return errTooLarge
	}
	return nil
}

// measureCall is __measure(meter, v), which gives v back.
func measureCall(args ...any) (any, error) {
	m, ok := args[0].(*meter)
	if !ok {
		return nil, errTooLarge
	}
	return args[1], m.measure(args[1])
}

// asInt reports the integer behind an int or a duration.
func asInt(v any) (n int64, isDuration, ok bool) {
	switch x := v.(type) {
	case int:
		return int64(x), false, true
	case time.Duration:
		return int64(x), true, true
	default:
		return 0, false, false
	}
}

// checkedOp applies op to two integers, or leaves other kinds to the library.
func checkedOp(
	other func(a, b any) any,
	op func(x, y int64) (int64, bool),
) func(args ...any) (any, error) {
	return func(args ...any) (any, error) {
		x, dx, ok := asInt(args[0])
		y, dy, ok2 := asInt(args[1])
		if !ok || !ok2 {
			return other(args[0], args[1]), nil
		}
		n, fits := op(x, y)
		if !fits {
			return nil, errOverflow
		}
		if dx || dy {
			return time.Duration(n), nil
		}
		return int(n), nil
	}
}

func addInts(x, y int64) (int64, bool) {
	n := x + y
	return n, (n > x) == (y > 0)
}

func subInts(x, y int64) (int64, bool) {
	n := x - y
	return n, (n < x) == (y > 0)
}

func mulInts(x, y int64) (int64, bool) {
	if x == 0 || y == 0 {
		return 0, true
	}
	n := x * y
	return n, n/y == x && (x != -1 || y != math.MinInt64) && (y != -1 || x != math.MinInt64)
}

func negate(args ...any) (any, error) {
	if n, _, ok := asInt(args[0]); ok && n == math.MinInt64 {
		return nil, errOverflow
	}
	return runtime.Negate(args[0]), nil
}

func absolute(args ...any) (any, error) {
	n, _, ok := asInt(args[0])
	switch {
	case ok && n == math.MinInt64:
		return nil, errOverflow
	case ok && n < 0:
		return runtime.Negate(args[0]), nil
	case ok:
		return args[0], nil
	}
	if f, isFloat := args[0].(float64); isFloat {
		return math.Abs(f), nil
	}
	return nil, errNumber
}

// toInt is int() that fails instead of returning a platform-defined number.
func toInt(args ...any) (any, error) {
	switch x := args[0].(type) {
	case int:
		return x, nil
	case time.Duration:
		return int(x), nil
	case float64:
		// The negated form also refuses NaN.
		if !(x >= math.MinInt64 && x < math.MaxInt64) {
			return nil, errNumber
		}
		return int(x), nil
	case string:
		n, err := strconv.Atoi(x)
		if err != nil {
			return nil, errNumber
		}
		return n, nil
	default:
		return nil, errNumber
	}
}

// toFloat is float() that refuses text meaning NaN or infinity, which compare
// false with everything or exceed every bound.
func toFloat(args ...any) (any, error) {
	switch x := args[0].(type) {
	case int:
		return float64(x), nil
	case float64:
		return x, nil
	case string:
		f, err := strconv.ParseFloat(x, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, errNumber
		}
		return f, nil
	default:
		return nil, errNumber
	}
}

// single fails for a list or an object.
func single(args ...any) (any, error) {
	switch args[0].(type) {
	case []any, map[string]any:
		return nil, errNotSingle
	default:
		return args[0], nil
	}
}

// present fails for nil. The path, if known, is the attribute that is absent.
func present(args ...any) (any, error) {
	if args[0] != nil {
		return args[0], nil
	}
	if path, _ := args[1].(string); path != "" {
		return nil, missingError{path}
	}
	return nil, errNoValue
}

// equal is the library's ==, counting what it visits.
func (m *meter) equal(a, b any, strict bool) (bool, error) {
	m.left--
	if s, ok := a.(string); ok {
		m.left -= len(s) / 1024
	}
	if m.left < 0 {
		return false, errTooLarge
	}
	switch x := a.(type) {
	case []any:
		y, ok := b.([]any)
		if !ok {
			break
		}
		if len(x) != len(y) {
			return false, nil
		}
		for i := range x {
			if same, err := m.equal(x[i], y[i], strict); err != nil || !same {
				return false, err
			}
		}
		return true, nil
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			break
		}
		if len(x) != len(y) {
			return false, nil
		}
		for k, item := range x {
			other, ok := y[k]
			if !ok {
				return false, nil
			}
			// Inside a map the library compares types as well as values.
			if same, err := m.equal(item, other, true); err != nil || !same {
				return false, err
			}
		}
		return true, nil
	}
	if strict {
		return reflect.DeepEqual(a, b), nil
	}
	return runtime.Equal(a, b), nil
}

// equalCall is __equal(meter, a, b).
func equalCall(args ...any) (any, error) {
	m, ok := args[0].(*meter)
	if !ok {
		return nil, errTooLarge
	}
	return m.equal(args[1], args[2], false)
}

// inCall is __in(meter, needle, list) for a needle that may be a container.
func inCall(args ...any) (any, error) {
	m, ok := args[0].(*meter)
	if !ok {
		return nil, errTooLarge
	}
	list, ok := args[2].([]any)
	if !ok {
		return runtime.In(args[1], args[2]), nil
	}
	for _, item := range list {
		if same, err := m.equal(item, args[1], false); err != nil || same {
			return same, err
		}
	}
	return false, nil
}
