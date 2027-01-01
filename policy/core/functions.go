package policy

import (
	"errors"
	"fmt"
	"net/netip"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/exprvm"
)

var (
	errFunction = errors.New("policy: function failed")
	errArgument = errors.New("policy: wrong argument type")
)

func supported(t reflect.Type, depth int) bool {
	if depth > 4 {
		return false
	}
	switch t {
	case timeType(), reflect.TypeFor[time.Duration](), reflect.TypeFor[any]():
		return true
	}
	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int64, reflect.Float64, reflect.String:
		return t.PkgPath() == ""
	case reflect.Slice:
		return supported(t.Elem(), depth+1)
	case reflect.Map:
		return t.Key() == reflect.TypeFor[string]() && supported(t.Elem(), depth+1)
	default:
		return false
	}
}

// function wraps fn for the expression binding. Engine limits apply to what it
// returns.
func (e *Engine) function(fn any) (exprvm.Func, error) {
	v := reflect.ValueOf(fn)
	if !v.IsValid() || v.Kind() != reflect.Func || v.IsNil() {
		return exprvm.Func{}, problem("not a function")
	}
	t := v.Type()
	if t.IsVariadic() || t.NumOut() < 1 || t.NumOut() > 2 || (t.NumOut() == 2 && t.Out(1) != reflect.TypeFor[error]()) {
		return exprvm.Func{}, problem("it must not be variadic and must return a value, or a value and an error")
	}
	for p := range t.Ins() {
		if !supported(p, 0) {
			return exprvm.Func{}, problem("unsupported parameter type %s", p)
		}
	}
	if !supported(t.Out(0), 0) {
		return exprvm.Func{}, problem("unsupported result type %s", t.Out(0))
	}
	call := func(args ...any) (out any, err error) {
		defer func() {
			if recover() != nil {
				out, err = nil, errFunction
			}
		}()
		if len(args) != t.NumIn() {
			return nil, errArgument
		}
		in := make([]reflect.Value, len(args))
		for i, a := range args {
			x, ok := argument(a, t.In(i))
			if !ok {
				return nil, errArgument
			}
			in[i] = x
		}
		res := v.Call(in)
		if len(res) == 2 && !res[1].IsNil() {
			return nil, errFunction
		}
		limits, err := e.limits.withDefaults()
		if err != nil {
			return nil, errFunction
		}
		c := converter{limits: limits}
		out, err = c.value(res[0], anySchema(), nil, 0)
		if err != nil {
			return nil, errFunction
		}
		return out, nil
	}
	in := make([]reflect.Type, t.NumIn())
	for i := range in {
		in[i] = plain(t.In(i))
	}
	out := []reflect.Type{plain(t.Out(0))}
	return exprvm.Func{Signature: reflect.FuncOf(in, out, false), Call: call}, nil
}

// plain is the type expressions see for t: their lists and maps hold any.
func plain(t reflect.Type) reflect.Type {
	switch t.Kind() {
	case reflect.Slice:
		return reflect.TypeFor[[]any]()
	case reflect.Map:
		return reflect.TypeFor[map[string]any]()
	default:
		return t
	}
}

// argument converts plain data to a parameter type without changing its value.
func argument(a any, t reflect.Type) (reflect.Value, bool) {
	if a == nil {
		return reflect.Value{}, false
	}
	v := reflect.ValueOf(a)
	if v.Type().AssignableTo(t) {
		return v, true
	}
	switch x := a.(type) {
	case int:
		if t.Kind() == reflect.Int64 || t.Kind() == reflect.Float64 {
			return v.Convert(t), true
		}
	case []any:
		if t.Kind() != reflect.Slice {
			break
		}
		out := reflect.MakeSlice(t, len(x), len(x))
		for i, item := range x {
			y, ok := argument(item, t.Elem())
			if !ok {
				return reflect.Value{}, false
			}
			out.Index(i).Set(y)
		}
		return out, true
	case map[string]any:
		if t.Kind() != reflect.Map {
			break
		}
		out := reflect.MakeMapWithSize(t, len(x))
		for k, item := range x {
			y, ok := argument(item, t.Elem())
			if !ok {
				return reflect.Value{}, false
			}
			out.SetMapIndex(reflect.ValueOf(k), y)
		}
		return out, true
	}
	return reflect.Value{}, false
}

// The names of the functions [WithStandardFunctions] offers.
const (
	// FuncGlob is glob(pattern, name) with the syntax of path.Match, where *
	// does not cross a slash. Patterns over 256 bytes are an error.
	FuncGlob = "glob"
	// FuncCIDRContains is cidrContains(prefix, address). An IPv4-mapped
	// address counts as IPv4; an IPv4-mapped prefix is an error.
	FuncCIDRContains = "cidrContains"
	// FuncHostMatches is hostMatches(pattern, host): an exact name, or
	// "*.example.com" for exactly one more label, ignoring ASCII case. A
	// trailing dot is significant: normalize names before comparing.
	FuncHostMatches = "hostMatches"
	// FuncSemverCompare is semverCompare(a, b), giving -1, 0 or 1 by the
	// precedence of Semantic Versioning 2.0.0. A leading "v" is accepted.
	FuncSemverCompare = "semverCompare"
)

// WithStandardFunctions enables the named functions, or all four without
// names. They are off by default.
func WithStandardFunctions(names ...string) Option {
	return func(e *Engine) error {
		if len(names) == 0 {
			names = []string{FuncGlob, FuncCIDRContains, FuncHostMatches, FuncSemverCompare}
		}
		for _, name := range names {
			var fn any
			var doc string
			switch name {
			case FuncGlob:
				fn, doc = globMatch, "glob(pattern, name): whether name matches the pattern; * does not cross a slash"
			case FuncCIDRContains:
				fn, doc = cidrContains, "cidrContains(prefix, address): whether the address is in the prefix"
			case FuncHostMatches:
				fn, doc = hostMatches, "hostMatches(pattern, host): an exact name, or *.example.com for one more label"
			case FuncSemverCompare:
				fn, doc = semverCompare, "semverCompare(a, b): -1, 0 or 1 by semantic version precedence"
			default:
				return fmt.Errorf("%w: unknown standard function %q", ErrInvalidOption, name)
			}
			if err := WithFunction(name, fn, doc)(e); err != nil {
				return err
			}
			if name == FuncGlob {
				f := e.funcs[name]
				f.Weight = globWeight
				e.funcs[name] = f
			}
		}
		return nil
	}
}

// globWeight charges glob by pattern length: path.Match retries the pattern at
// every position of the name.
func globWeight(literals []*string) int64 {
	size := maxGlobPattern
	if len(literals) > 0 && literals[0] != nil {
		size = min(size, len(*literals[0]))
	}
	return 1 + int64(size)/16
}

const maxGlobPattern = 256

func globMatch(pattern, name string) (bool, error) {
	if len(pattern) > maxGlobPattern {
		return false, errArgument
	}
	ok, err := path.Match(pattern, name)
	if err != nil {
		return false, errArgument
	}
	return ok, nil
}

func cidrContains(prefix, address string) (bool, error) {
	p, err := netip.ParsePrefix(prefix)
	// An IPv4-mapped prefix would match no address, since those are unmapped.
	if err != nil || p.Addr().Is4In6() {
		return false, errArgument
	}
	a, err := netip.ParseAddr(address)
	if err != nil || a.Zone() != "" {
		return false, errArgument
	}
	return p.Contains(a.Unmap()), nil
}

func hostMatches(pattern, host string) bool {
	pattern, host = lowerASCII(pattern), lowerASCII(host)
	if suffix, ok := strings.CutPrefix(pattern, "*"); ok {
		label, ok := strings.CutSuffix(host, suffix)
		return ok && strings.HasPrefix(suffix, ".") && label != "" && !strings.Contains(label, ".")
	}
	return pattern != "" && pattern == host
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

type semver struct {
	core [3]string
	pre  []string
}

func parseSemver(s string) (semver, bool) {
	s = strings.TrimPrefix(s, "v")
	s, build, hasBuild := strings.Cut(s, "+")
	s, pre, hasPre := strings.Cut(s, "-")
	var v semver
	parts := strings.Split(s, ".")
	if len(parts) != 3 || hasBuild && !identifiers(strings.Split(build, "."), false) {
		return v, false
	}
	for i, p := range parts {
		if !number(p) || len(p) > 1 && p[0] == '0' {
			return v, false
		}
		v.core[i] = p
	}
	if hasPre {
		v.pre = strings.Split(pre, ".")
		if !identifiers(v.pre, true) {
			return v, false
		}
	}
	return v, true
}

func number(s string) bool {
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil && strings.Trim(s, "0123456789") == ""
}

func identifiers(ids []string, noLeadingZero bool) bool {
	for _, id := range ids {
		if id == "" || strings.Trim(id, "0123456789-abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			return false
		}
		if noLeadingZero && len(id) > 1 && id[0] == '0' && strings.Trim(id, "0123456789") == "" {
			return false
		}
	}
	return true
}

// compareNumeric compares digit strings without leading zeros.
func compareNumeric(a, b string) int {
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func semverCompare(a, b string) (int, error) {
	x, ok := parseSemver(a)
	y, ok2 := parseSemver(b)
	if !ok || !ok2 {
		return 0, errArgument
	}
	for i := range x.core {
		if c := compareNumeric(x.core[i], y.core[i]); c != 0 {
			return c, nil
		}
	}
	switch {
	case len(x.pre) == 0 && len(y.pre) == 0:
		return 0, nil
	case len(x.pre) == 0:
		return 1, nil
	case len(y.pre) == 0:
		return -1, nil
	}
	for i := range min(len(x.pre), len(y.pre)) {
		p, q := x.pre[i], y.pre[i]
		pn, qn := strings.Trim(p, "0123456789") == "", strings.Trim(q, "0123456789") == ""
		var c int
		switch {
		case pn && qn:
			c = compareNumeric(p, q)
		case pn:
			c = -1
		case qn:
			c = 1
		default:
			c = strings.Compare(p, q)
		}
		if c != 0 {
			return c, nil
		}
	}
	return compareNumeric(strconv.Itoa(len(x.pre)), strconv.Itoa(len(y.pre))), nil
}
