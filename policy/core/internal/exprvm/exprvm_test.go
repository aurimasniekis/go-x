package exprvm_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/exprvm"
)

func env() exprvm.Env {
	of := func(k exprvm.Kind) *exprvm.Type { return &exprvm.Type{Kind: k} }
	field := func(t *exprvm.Type, required bool) *exprvm.Field { return &exprvm.Field{Type: t, Required: required} }
	object := &exprvm.Type{Kind: exprvm.Object, Fields: map[string]*exprvm.Field{
		"req": field(of(exprvm.Int), true), "opt": field(of(exprvm.Int), false),
	}}
	open := &exprvm.Type{Kind: exprvm.Object, Open: true, Fields: map[string]*exprvm.Field{}}
	fn := func(ret any, call func(...any) (any, error)) exprvm.Func {
		return exprvm.Func{Signature: reflect.TypeOf(ret), Call: call}
	}
	constant := func(v any) func(...any) (any, error) {
		return func(...any) (any, error) { return v, nil }
	}
	return exprvm.Env{
		Root: &exprvm.Type{Kind: exprvm.Object, Fields: map[string]*exprvm.Field{
			"o":     field(object, true),
			"maybe": field(object, false),
			"open":  field(open, true),
			"ints":  field(&exprvm.Type{Kind: exprvm.List, Elem: of(exprvm.Int)}, true),
			"objs":  field(&exprvm.Type{Kind: exprvm.List, Elem: object}, true),
			"dyn":   field(nil, true),
			"s":     field(of(exprvm.String), true),
			"i":     field(of(exprvm.Int), true),
			"f":     field(of(exprvm.Float), true),
			"b":     field(of(exprvm.Bool), true),
			"t":     field(of(exprvm.Time), true),
		}},
		Params: &exprvm.Type{Kind: exprvm.Object, Fields: map[string]*exprvm.Field{"p": field(of(exprvm.Int), true)}},
		Funcs: map[string]exprvm.Func{
			"yes":  fn((func() bool)(nil), constant(true)),
			"word": fn((func() string)(nil), constant("w")),
			"one":  fn((func() int)(nil), constant(1)),
			"half": fn((func() float64)(nil), constant(0.5)),
			"when": fn((func() time.Time)(nil), constant(time.Unix(0, 0))),
			"boom": fn((func() bool)(nil), func(...any) (any, error) { panic("boom") }),
		},
		Limits: exprvm.Limits{Bytes: 4096, Nodes: 500, Depth: 2, Items: 10, String: 4096, Compare: 1 << 20, Input: 1 << 20},
	}
}

func input() map[string]any {
	obj := map[string]any{"req": 1}
	return map[string]any{
		"o": obj, "open": map[string]any{"k": 2}, "ints": []any{1, 2}, "objs": []any{obj},
		"dyn": map[string]any{"list": []any{"x"}, "n": 3}, "s": "abc", "i": 4, "f": 1.5, "b": true,
		"t": time.Unix(100, 0),
	}
}

func run(t *testing.T, source string) (any, error) {
	t.Helper()
	p, err := exprvm.Compile(source, env(), exprvm.AnyResult)
	if err != nil {
		t.Fatalf("%s: %v", source, err)
	}
	return p.Run(exprvm.Variables(input(), map[string]any{"p": 5}, time.Unix(200, 0).UTC()))
}

func TestRun(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]any{
		"o.req + params.p":                   6,
		"o?.opt ?? 7":                        7,
		"maybe?.req ?? 8":                    8,
		"maybe ?? o":                         map[string]any{"req": 1},
		"open.k":                             2,
		"open[s] ?? 0":                       nil,
		"open?.[s] ?? 0":                     0,
		"dyn.list[0]":                        "x",
		"dyn[\"n\"]":                         3,
		"dyn?.nothing ?? 1":                  1,
		"ints[-1]":                           2,
		"ints[i - 4]":                        1,
		"all(objs, .req == 1)":               true,
		"count(ints, # > 1)":                 1,
		"count([true, false])":               1,
		"yes() and word() == \"w\"":          true,
		"one() + 1":                          2,
		"half() * 2":                         1.0,
		"when() < now":                       true,
		"len(s) + len(ints) + len(dyn.list)": 6,
		"not b or -i < +i":                   true,
		"b ? s : \"no\"":                     "abc",
		"[i, f][1]":                          1.5,
		"lower(s) + upper(s) + trim(s)":      "abcABCabc",
		"string(i) + string(dyn.n)":          "43",
		"int(\"2\") + int(f)":                3,
		"float(\"2\") + abs(f)":              3.5,
		"max(ints) + min(i, 2)":              4,
		"t - t == duration(\"0s\")":          true,
		"t + duration(\"1s\") > t":           true,
		"date(\"1970-01-02\") > t":           true,
		"s in [\"abc\"] and \"k\" in open and 1 in ints": true,
		"s in dyn":                              false,
		"s contains \"b\" and s matches \"^a\"": true,
		"objs[0] == o and dyn == dyn":           true,
		"i % 3 + i * 2 - 1":                     8,
		"i / 2 + 2 ** 2":                        6.0,
		"(dyn.n ?? 0) + 1":                      4,
		"dyn.n + dyn.n":                         6,
	} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			got, err := run(t, source)
			if want == nil {
				if err == nil {
					t.Fatalf("got %v", got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, %v, want %#v", got, err, want)
			}
		})
	}
}

func TestRunErrors(t *testing.T) {
	t.Parallel()
	for source, missing := range map[string]string{
		"o.opt":            "o.opt",
		"maybe.req":        "maybe",
		"open.none":        "open.none",
		"open[s]":          "open[...]",
		"dyn.list[5]":      "dyn.list[...]",
		"dyn.list.x":       "",
		"dyn[0]":           "",
		"dyn.n.x":          "",
		"dyn.n?.x":         "",
		"dyn.none?.x.y":    "dyn.none",
		"dyn.list[s]":      "",
		"ints[9]":          "ints[...]",
		"boom()":           "",
		"int(s)":           "",
		"all(dyn.n, true)": "",
	} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			_, err := run(t, source)
			var re *exprvm.RunError
			if !errors.As(err, &re) || re.Missing != missing {
				t.Fatalf("%v, want missing %q", err, missing)
			}
			if !strings.Contains(re.Error(), ":") {
				t.Error(re.Error())
			}
		})
	}
}

// The operators the walker replaces keep their results.
func TestChecked(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]any{
		"-i": -4, "-f": -1.5, "-dyn.n": -3, "i - 10": -6, "i * 0": 0, "abs(i - 10)": 6, "abs(i)": 4, "abs(-f)": 1.5,
		"abs(dyn.n)": 3, "int(f)": 1, "int(\"-5\")": -5, "int(i)": 4, "int(t - t)": 0, "float(i)": 4.0,
		"float(f)": 1.5, "float(\"2.5\")": 2.5, "dyn.n * dyn.n": 9, "dyn.n - 1": 2, "dyn.n + 0.5": 3.5,
		"duration(\"1s\") * 2 == duration(\"2s\")": true, "duration(\"1s\") + duration(\"1s\") > duration(\"1s\")": true,
		"dyn == dyn and dyn != open": true, "o == objs[0] and o != open": true, "o in objs": true, "open in objs": false,
		"dyn.list == [\"x\"]": true, "dyn.list != [\"y\"]": true, "dyn.n in ints": false,
		"max(dyn.n, 7)": 7, "min(dyn.list) ?? 0": nil,
	} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			got, err := run(t, source)
			if want == nil {
				if err == nil {
					t.Fatalf("got %v", got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, %v, want %#v", got, err, want)
			}
		})
	}
	for _, source := range []string{
		"i + 9223372036854775807", "i * 9223372036854775807", "-9223372036854775807 - i", "int(\"x\")",
		"int(f * 100000000000000000000.0)", "float(\"nan\")", "float(s)", "abs(dyn)", "max(ints, dyn)",
		"dyn in open",
	} {
		if _, err := run(t, source); err == nil {
			t.Errorf("%s ran", source)
		}
	}
}

func TestCompareBudget(t *testing.T) {
	t.Parallel()
	small := env()
	small.Limits.Compare = 2
	for _, source := range []string{"dyn == dyn", "dyn != dyn", "dyn in [dyn]", "max(dyn.list) == 1", "o == o"} {
		p, err := exprvm.Compile(source, small, exprvm.AnyResult)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		vars := exprvm.Variables(input(), nil, time.Unix(0, 0))
		// The budget is for the whole evaluation and is not refilled.
		var last error
		for range 3 {
			_, last = p.Run(vars)
		}
		if last == nil {
			t.Errorf("%s stayed within the budget", source)
		}
	}
}

func TestCompileErrors(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"(", "nope", "o.nope", "o[s]", "ints.x", "s.x", "s.x()", "o.req()", "nope()", "(yes)()", "filter(ints, true)",
		"b\"x\" == s", "ints[1:]", "{}", "let a = 1; a", "1; 2", "1..2", "s matches s", "abs(1, 2)", "trim()",
		"all(ints, all(ints, all(ints, true)))", "#", "__x", "$env", "reduce(ints, #acc)", "i + s", "nope ? 1 : 2", "b ?: b", "dyn?.x ?: b",
		"b ? nope : 2", "b ? 1 : nope", "[nope]", "-nope", "nope == 1", "1 == nope", "open[nope]", "len(nope)",
		"yes(nope)", "yes(1)", "count(ints, nope)", "!nil?.x", "#index", "all(ints, #index == 0)", "\"a\" in s",
	} {
		if _, err := exprvm.Compile(source, env(), exprvm.AnyResult); err == nil {
			t.Errorf("%s compiled", source)
		}
	}
	if _, err := exprvm.Compile("s", env(), exprvm.BoolResult); err == nil {
		t.Error("a string condition compiled")
	}
}

func TestCost(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("# == 1 and ", 9) + "true"
	for source, want := range map[string]int64{
		"b":                           1,
		"all(ints, true)":             12,
		"all(ints, any(ints, true))":  122,
		"s matches \"a\"":             1987,
		"any(ints, s contains \"a\")": 19872,
		"i in [1, 2, 3]":              9,
		"i in ints":                   13,
		"dyn == dyn":                  17,
		"yes()":                       1985,
		"len(\"abcdefgh\")":           2,
		"count(ints)":                 12,
		"s in open":                   7,
		// Strings are charged by length, and so is every node of a loop body.
		"s == s":                       7,
		"s < s":                        7,
		"s startsWith s":               7,
		"hasSuffix(s, s)":              7,
		"s != \"x\"":                   3,
		"all(ints, " + long + ")":      10*(9*3+10) + 2,
		"s matches \"^[a-z]{40,60}$\"": 3 + 1984*6,
	} {
		p, err := exprvm.Compile(source, env(), exprvm.AnyResult)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if p.Cost != want {
			t.Errorf("%s costs %d, want %d", source, p.Cost, want)
		}
	}
	huge := env()
	huge.Limits.Items, huge.Limits.Depth = 1<<30, 8
	p, err := exprvm.Compile(strings.Repeat("all(ints, ", 4)+"true"+strings.Repeat(")", 4), huge, exprvm.AnyResult)
	if err != nil || p.Cost < 1<<60 {
		t.Errorf("cost did not saturate: %v %v", p, err)
	}
}

// A string keeps its length however it is passed on.
func TestLengthIsNotForgotten(t *testing.T) {
	t.Parallel()
	e := env()
	e.Funcs["size"] = exprvm.Func{
		Signature: reflect.TypeOf((func(string) int)(nil)),
		Call:      func(...any) (any, error) { return 0, nil },
	}
	cost := func(source string) int64 {
		t.Helper()
		p, err := exprvm.Compile(source, e, exprvm.AnyResult)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		return p.Cost
	}
	for source, atLeast := range map[string]string{
		"[s + s][0] matches \"a\"":             "(s + s) matches \"a\"",
		"[[s + s]][0][0] matches \"a\"":        "(s + s) matches \"a\"",
		"(b ? [s + s] : [s])[0] matches \"a\"": "(s + s) matches \"a\"",
		"all([s + s], # matches \"a\")":        "(s + s) matches \"a\"",
		"size(s + s)":                          "(s + s) matches \"a\"",
		"lower(upper(s)) matches \"a\"":        "upper(s) matches \"a\" and s matches \"a\"",
	} {
		if got, want := cost(source), cost(atLeast)-1; got < want {
			t.Errorf("%s costs %d, less than the %d of %s", source, got, want, atLeast)
		}
	}
}

// Values of unknown type count as the longest string, long needles make "in"
// dearer, and a sign keeps the length.
func TestSizeCharges(t *testing.T) {
	t.Parallel()
	e := env()
	cost := func(source string) int64 {
		t.Helper()
		p, err := exprvm.Compile(source, e, exprvm.AnyResult)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		return p.Cost
	}
	// max gives a value of unknown type that no operand lent a length.
	if got := cost(`max(ints) matches "a"`); got < cost(`s matches "a"`) {
		t.Errorf("unknown value: %d", got)
	}
	// Ten needles of 4 KiB are 40 KiB, more than the ten items.
	if got, want := cost("s in [s, s, s, s, s, s, s, s, s, s]"), int64(1+1+1+10+40); got != want {
		t.Errorf("long needles: %d, want %d", got, want)
	}
	for _, sign := range []string{"+", "-"} {
		if got, want := cost(sign+`(dyn.n + dyn.n) matches "a"`), cost(`(dyn.n + dyn.n) matches "a"`); got < want {
			t.Errorf("%s loses the length: %d, want at least %d", sign, got, want)
		}
	}
}

// The middle of a chain is copied whatever it is made of.
func TestChainCopies(t *testing.T) {
	t.Parallel()
	for _, middle := range []string{
		"i", "4", "f", "-i", "(i + 1)", "o.req", "o?.opt", "dyn.n", "len(s)", "one()", "len([i, 1])", "(b ? i : 4)",
		"count(ints, # > 0)", "(nil ?? i)",
	} {
		source := "0 <= " + middle + " <= 100"
		p, err := exprvm.Compile(source, env(), exprvm.BoolResult)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		got, err := p.Run(exprvm.Variables(input(), nil, time.Unix(0, 0)))
		if missing := middle == "o?.opt"; missing != (err != nil) || !missing && got != (middle != "-i") {
			t.Errorf("%s: %v %v", source, got, err)
		}
	}
	for _, source := range []string{"s < \"b\" < \"c\"", "true == b != false", "b == (b ?: b) == b"} {
		if _, err := exprvm.Compile(source, env(), exprvm.BoolResult); (err != nil) != strings.Contains(source, "?:") {
			t.Errorf("%s: %v", source, err)
		}
	}
}

func TestReads(t *testing.T) {
	t.Parallel()
	p, err := exprvm.Compile("o.req == 1 and o == o and now > t and dyn.list[0] == s and params.p > open[s] and maybe?.opt == 1", env(), exprvm.AnyResult)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range p.Reads {
		got = append(got, strings.Join(r, "."))
	}
	want := "dyn.list maybe.opt now o.req open params.p s t"
	if strings.Join(got, " ") != want {
		t.Errorf("reads %v, want %s", got, want)
	}
}

func TestIsBuiltin(t *testing.T) {
	t.Parallel()
	if !exprvm.IsBuiltin("len") || exprvm.IsBuiltin("split") || exprvm.Time.String() != "time" {
		t.Fail()
	}
}
