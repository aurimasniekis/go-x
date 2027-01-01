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
		Limits: exprvm.Limits{Bytes: 4096, Nodes: 500, Depth: 2, Items: 10, String: 4096},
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
		"string(i) + string(ints)":           "4[1 2]",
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

func TestCompileErrors(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"(", "nope", "o.nope", "o[s]", "ints.x", "s.x", "s.x()", "o.req()", "nope()", "(yes)()", "filter(ints, true)",
		"b\"x\" == s", "ints[1:]", "{}", "let a = 1; a", "1; 2", "1..2", "s matches s", "abs(1, 2)", "trim()",
		"all(ints, all(ints, all(ints, true)))", "#", "__x", "$env", "reduce(ints, #acc)", "i + s", "nope ? 1 : 2",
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
	for source, want := range map[string]int64{
		"b":                           0,
		"all(ints, true)":             10,
		"all(ints, any(ints, true))":  110,
		"s matches \"a\"":             1999,
		"any(ints, s contains \"a\")": 20000,
		"i in [1, 2, 3]":              3,
		"i in ints":                   10,
		"dyn == dyn":                  10,
		"yes()":                       1999,
		"len(\"abcdefgh\")":           0,
		"count(ints)":                 10,
		"s in open":                   0,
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
