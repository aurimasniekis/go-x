package policytest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

func program(tb testing.TB, policies ...string) *policy.Program {
	tb.Helper()
	text := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{"reference": {Type: policy.TypeString}}}
	e, err := policy.New(
		policy.WithObligationType("credential.use", text, policy.Repeat),
		policy.WithObligationType("limit", &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{"n": {Type: policy.TypeInt}}}, policy.Repeat),
		policy.WithResultType("pool", &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{"n": {Type: policy.TypeInt}}}),
	)
	if err != nil {
		tb.Fatal(err)
	}
	set := policy.Set{Layers: []policy.Layer{{Name: "main", Mode: policy.Grant}}}
	for _, y := range policies {
		p, err := policy.ParseYAML([]byte("apiVersion: policy/v1\n" + y))
		if err != nil {
			tb.Fatal(err)
		}
		set.Layers[0].Policies = append(set.Layers[0].Policies, p)
	}
	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{
		"who": {Type: policy.TypeString}, "at": {Type: policy.TypeTime},
	}}
	prog, err := e.Compile(tb.Context(), set, schema)
	if err != nil {
		tb.Fatal(err)
	}
	return prog
}

const access = `id: access
default: {effect: deny}
rules:
  - id: alice
    when: who == "alice"
    result:
      effect: allow
      obligations: [{type: limit, parameters: {n: 9007199254740991}}]
  - id: bob
    when: who == "bob"
    result: {effect: require_approval}
  - id: off
    disabled: true
    result: {effect: allow}
  - id: later
    when: who == "carol" and now > at
    result: {effect: allow}
`

func who(name string) map[string]any { return map[string]any{"who": name} }

const suiteYAML = `apiVersion: policy/test/v1
cases:
  - name: alice
    input: {who: alice}
    expect:
      effect: allow
      obligations: [{type: limit, parameters: {n: 9007199254740991}}]
      reasons: [access/alice]
  - name: bob
    input: {who: bob}
    expect: {effect: require_approval}
  - name: nobody
    input: {who: nobody}
    expect: {effect: deny, reasons: ["access/(default)"]}
  - name: no name
    input: {}
    expect: {error: indeterminate}
  - name: unknown field
    input: {what: 1}
    expect: {error: invalid_input}
  - name: carol after
    now: "2027-01-02T00:00:00Z"
    input: {who: carol, at: "2027-01-01T00:00:00Z"}
    expect: {effect: allow}
`

func TestRunPasses(t *testing.T) {
	t.Parallel()
	s, err := policytest.ParseYAML([]byte(suiteYAML))
	if err != nil {
		t.Fatal(err)
	}
	report := policytest.Check(t, program(t, access), s)
	if !report.Passed() || report.Total != 6 {
		t.Errorf("report = %+v", report)
	}
}

func TestCoverage(t *testing.T) {
	t.Parallel()
	s := policytest.Suite{Cases: []policytest.Case{
		{Name: "a", Input: who("alice"), Expect: &policytest.Expect{Effect: new(policy.EffectDeny)}},
		{Name: "none", Input: map[string]any{}, Expect: &policytest.Expect{Error: policytest.OutcomeIndeterminate}},
	}}
	report, err := policytest.Run(t.Context(), program(t, access), s)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string][3]int{}
	for _, r := range report.Coverage {
		counts[r.Rule] = [3]int{r.Matched, r.NotMatched, r.Failed}
	}
	want := map[string][3]int{"alice": {1, 0, 1}, "bob": {0, 1, 1}, "off": {}, "later": {0, 1, 1}, "": {}}
	for rule, w := range want {
		if counts[rule] != w {
			t.Errorf("rule %q: matched, not matched, failed = %v, want %v", rule, counts[rule], w)
		}
	}
	var uncovered []string
	for _, r := range report.Coverage.Uncovered() {
		uncovered = append(uncovered, r.Rule)
	}
	if !slices.Equal(uncovered, []string{"bob", "later", ""}) {
		t.Errorf("uncovered = %q", uncovered)
	}
	if got := report.Coverage.Percent(); got != 25 {
		t.Errorf("Percent() = %d, want 25", got)
	}
	if got := (policytest.Coverage{}).Percent(); got != 100 {
		t.Errorf("empty Percent() = %d", got)
	}
}

// recorder is a TB that keeps what Check reports.
type recorder struct {
	*testing.T
	messages []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func TestRunReportsFailures(t *testing.T) {
	t.Parallel()
	prog := program(t, access)
	tests := []struct {
		name  string
		input any
		want  policytest.Expect
		has   []string
	}{
		{"effect", who("bob"), policytest.Expect{Effect: new(policy.EffectAllow)}, []string{"got require_approval, want allow"}},
		{"error expected", who("bob"), policytest.Expect{Error: policytest.OutcomeIndeterminate}, []string{"want indeterminate"}},
		{"only results", who("bob"), policytest.Expect{Results: []policy.Result{{Type: "pool"}}}, []string{"want none"}},
		{"obligation not expected", who("alice"), policytest.Expect{Effect: new(policy.EffectAllow)}, []string{"obligations not expected"}},
		{"obligation differs", who("alice"), policytest.Expect{
			Effect:      new(policy.EffectAllow),
			Obligations: []policy.Obligation{{Type: "limit", Parameters: map[string]any{"n": 9007199254740990}}},
		}, []string{"obligations missing", "obligations not expected"}},
		{"results", who("bob"), policytest.Expect{Effect: new(policy.EffectRequireApproval), Results: []policy.Result{{Type: "pool"}}}, []string{"results: got"}},
		{"reason", who("bob"), policytest.Expect{Effect: new(policy.EffectRequireApproval), Reasons: []string{"access/alice"}}, []string{`reason "access/alice" missing`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tb := &recorder{T: t}
			report := policytest.Check(tb, prog, policytest.Suite{Cases: []policytest.Case{{Name: "c", Input: tt.input, Expect: &tt.want}}})
			if report.Passed() || len(report.Failures) != 1 {
				t.Fatalf("report = %+v", report)
			}
			all := strings.Join(tb.messages, "\n")
			for _, want := range tt.has {
				if !strings.Contains(all, want) {
					t.Errorf("messages %q do not contain %q", all, want)
				}
			}
		})
	}
}

func TestCheckReportsRunError(t *testing.T) {
	t.Parallel()
	tb := &recorder{T: t}
	if report := policytest.Check(tb, program(t, access), policytest.Suite{}); report.Passed() || len(tb.messages) != 1 {
		t.Errorf("report = %+v, messages = %q", report, tb.messages)
	}
}

const pool = `id: pool
strategy: first_applicable
rules:
  - id: alice
    when: who == "alice"
    result: {type: pool, parameters: {n: 1}}
default: {type: pool, parameters: {n: 2}}
`

func TestTypedResults(t *testing.T) {
	t.Parallel()
	s, err := policytest.ParseJSON([]byte(`{"apiVersion":"policy/test/v1","cases":[
		{"name":"alice","input":{"who":"alice"},"expect":{"results":[{"type":"pool","parameters":{"n":1}}]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	policytest.Check(t, program(t, pool), s)
}

func TestCompare(t *testing.T) {
	t.Parallel()
	before := program(t, `id: access
default: {effect: deny}
rules:
  - {id: a, when: who == "denied", result: {effect: allow}}
  - {id: b, when: who == "asks", result: {effect: require_approval}}
  - {id: c, when: who == "tightened", result: {effect: allow}}
  - {id: d, when: who == "changed", result: {effect: allow, obligations: [{type: credential.use, parameters: {reference: read}}]}}
  - {id: e, when: who == "same", result: {effect: allow, obligations: [{type: limit, parameters: {n: 1}}]}}
  - {id: f, when: who == "breaks", result: {effect: allow}}
  - {id: g, when: who == "doubled", result: {effect: allow, obligations: [{type: limit}]}}
`)
	after := program(t, `id: access
default: {effect: deny}
rules:
  - {id: a, when: who == "newly", result: {effect: allow, obligations: [{type: limit}]}}
  - {id: b, when: who == "asks", result: {effect: allow}}
  - {id: c, when: who == "tightened", result: {effect: require_approval}}
  - {id: d, when: who == "changed", result: {effect: allow, obligations: [{type: credential.use, parameters: {reference: write}}]}}
  - {id: e, when: who == "same", result: {effect: allow, obligations: [{type: limit, parameters: {n: 1}}]}}
  - {id: f, when: who == "breaks" and at > now, result: {effect: allow}}
  - {id: g, when: who == "doubled", result: {effect: allow, obligations: [{type: limit}]}}
  - {id: h, when: who == "doubled", result: {effect: allow, obligations: [{type: limit}]}}
  - {id: i, when: who == "widened", result: {effect: require_approval}}
`)
	var cases []policytest.Case
	for _, name := range []string{"newly", "denied", "asks", "tightened", "changed", "same", "breaks", "doubled", "widened", "nobody"} {
		cases = append(cases, policytest.Case{Name: name, Input: who(name)})
	}
	got, err := policytest.Compare(t.Context(), before, after, cases)
	if err != nil {
		t.Fatal(err)
	}
	names := func(list []policytest.Difference) []string {
		var out []string
		for _, d := range list {
			out = append(out, d.Case)
		}
		return out
	}
	for _, tt := range []struct {
		list string
		got  []policytest.Difference
		want []string
	}{
		{"newly allowed", got.NewlyAllowed, []string{"newly", "asks"}},
		{"newly approval", got.NewlyApproval, []string{"tightened", "widened"}},
		{"newly denied", got.NewlyDenied, []string{"denied", "breaks"}},
		{"obligations", got.ObligationsChanged, []string{"newly", "changed", "doubled"}},
		{"results", got.ResultsChanged, nil},
		{"newly failing", got.NewlyFailing, []string{"breaks"}},
	} {
		if !slices.Equal(names(tt.got), tt.want) {
			t.Errorf("%s = %q, want %q", tt.list, names(tt.got), tt.want)
		}
	}
	if got.Total != 10 || got.Different != 8 || got.Equal() {
		t.Errorf("total %d, different %d", got.Total, got.Different)
	}
	changed := got.ObligationsChanged[1]
	if len(changed.Added) != 1 || changed.Added[0].Parameters["reference"] != "write" ||
		len(changed.Removed) != 1 || changed.Removed[0].Parameters["reference"] != "read" {
		t.Errorf("changed = %+v", changed)
	}
	if d := got.NewlyApproval[1]; d.Before != policytest.OutcomeDeny || d.After != policytest.OutcomeRequireApproval {
		t.Errorf("widened = %+v", d)
	}
	same, err := policytest.Compare(t.Context(), before, before, cases)
	if err != nil || !same.Equal() {
		t.Errorf("a program differs from itself: %+v, %v", same, err)
	}
}

func TestCompareResults(t *testing.T) {
	t.Parallel()
	other := strings.Replace(pool, "n: 1", "n: 3", 1)
	got, err := policytest.Compare(t.Context(), program(t, pool), program(t, other),
		[]policytest.Case{{Name: "alice", Input: who("alice")}, {Name: "bob", Input: who("bob")}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Different != 1 || len(got.ResultsChanged) != 1 || len(got.ResultsChanged[0].ResultsBefore) != 1 || len(got.ResultsChanged[0].ResultsAfter) != 1 {
		t.Errorf("got %+v", got)
	}
}

// A bound on the detail stops a run instead of collecting it all.
func TestMaxDetail(t *testing.T) {
	t.Parallel()
	prog := program(t, access)
	denied := program(t, "id: access\n")
	cases := []policytest.Case{{Name: "a", Input: who("alice"), Expect: &policytest.Expect{Effect: new(policy.EffectDeny)}}}
	if _, err := policytest.Run(t.Context(), prog, policytest.Suite{Cases: cases}, policytest.WithMaxDetail(10)); !errors.Is(err, policytest.ErrTooLarge) {
		t.Errorf("Run: %v", err)
	}
	if _, err := policytest.Compare(t.Context(), prog, denied, cases, policytest.WithMaxDetail(10)); !errors.Is(err, policytest.ErrTooLarge) {
		t.Errorf("Compare: %v", err)
	}
	if _, err := policytest.Compare(t.Context(), prog, denied, cases, policytest.WithMaxDetail(1<<20)); err != nil {
		t.Errorf("within the bound: %v", err)
	}
	// Cases that do not differ take no room.
	if _, err := policytest.Compare(t.Context(), prog, prog, cases, policytest.WithMaxDetail(10)); err != nil {
		t.Errorf("no difference: %v", err)
	}
	if _, err := policytest.Run(t.Context(), prog, policytest.Suite{Cases: cases}, policytest.WithMaxDetail(0)); !errors.Is(err, policytest.ErrInvalidOption) {
		t.Errorf("zero: %v", err)
	}
}

// Both programs of a comparison see one time per case.
func TestClock(t *testing.T) {
	t.Parallel()
	timed := program(t, `id: access
rules:
  - {id: a, when: 'now < date("2027-06-01")', result: {effect: allow}}
`)
	reads := 0
	clock := policytest.WithClock(func() time.Time {
		reads++
		return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(reads-1, 0, 0)
	})
	cases := []policytest.Case{{Name: "first", Input: who("a")}, {Name: "second", Input: who("a")}}
	got, err := policytest.Compare(t.Context(), timed, timed, cases, clock)
	if err != nil || !got.Equal() || reads != 2 {
		t.Errorf("got %+v, %v after %d reads", got, err, reads)
	}
}

func TestCallErrors(t *testing.T) {
	t.Parallel()
	prog := program(t, access)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expect := &policytest.Expect{Effect: new(policy.EffectDeny)}
	good := []policytest.Case{{Name: "a", Input: who("a"), Expect: expect}}
	tests := []struct {
		name  string
		ctx   context.Context //nolint:containedctx // the context under test
		suite policytest.Suite
		opts  []policytest.Option
		want  error
	}{
		{"canceled", canceled, policytest.Suite{Cases: good}, nil, context.Canceled},
		{"nil clock", t.Context(), policytest.Suite{Cases: good}, []policytest.Option{policytest.WithClock(nil)}, policytest.ErrInvalidOption},
		{"version", t.Context(), policytest.Suite{APIVersion: "v9", Cases: good}, nil, policytest.ErrInvalidSuite},
		{"no cases", t.Context(), policytest.Suite{}, nil, policytest.ErrInvalidSuite},
		{"no expectation", t.Context(), policytest.Suite{Cases: []policytest.Case{{Name: "a"}}}, nil, policytest.ErrInvalidSuite},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := policytest.Run(tt.ctx, prog, tt.suite, tt.opts...); !errors.Is(err, tt.want) {
				t.Errorf("Run: %v", err)
			}
			if tt.name == "version" || tt.name == "no expectation" {
				return // Compare takes cases and ignores expectations
			}
			if _, err := policytest.Compare(tt.ctx, prog, prog, tt.suite.Cases, tt.opts...); !errors.Is(err, tt.want) {
				t.Errorf("Compare: %v", err)
			}
		})
	}
}

// ended is a context that ends after the first check of Run and Compare, while
// the program runs.
type ended struct {
	context.Context //nolint:containedctx // it is the context under test

	left *int
}

func (e ended) Err() error {
	if *e.left--; *e.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestCanceledWhileEvaluating(t *testing.T) {
	t.Parallel()
	prog := program(t, access)
	cases := []policytest.Case{{Name: "a", Input: who("a"), Expect: &policytest.Expect{Effect: new(policy.EffectDeny)}}}
	canceledRuns, canceledCompares := 0, 0
	// An ended context is the context's error, never an outcome of a case.
	for checks := range 8 {
		run := checks
		report, err := policytest.Run(ended{t.Context(), &run}, prog, policytest.Suite{Cases: cases})
		switch {
		case errors.Is(err, context.Canceled):
			canceledRuns++
		case err != nil || !report.Passed():
			t.Errorf("Run after %d checks: %+v, %v", checks, report, err)
		}
		compare := checks
		diff, err := policytest.Compare(ended{t.Context(), &compare}, prog, prog, cases)
		switch {
		case errors.Is(err, context.Canceled):
			canceledCompares++
		case err != nil || !diff.Equal():
			t.Errorf("Compare after %d checks: %+v, %v", checks, diff, err)
		}
	}
	// Both ended while evaluating, not only before it.
	if canceledRuns < 2 || canceledCompares < 2 {
		t.Errorf("canceled %d runs and %d comparisons", canceledRuns, canceledCompares)
	}
}

// A program that was not compiled is an error, not a panic.
func TestNilProgram(t *testing.T) {
	t.Parallel()
	prog := program(t, access)
	cases := []policytest.Case{{Name: "a", Input: who("a"), Expect: &policytest.Expect{Effect: new(policy.EffectDeny)}}}
	for _, p := range []*policy.Program{nil, {}} {
		if got := p.Rules(); len(got) != 0 {
			t.Errorf("rules %v", got)
		}
		if _, err := policytest.Run(t.Context(), p, policytest.Suite{Cases: cases}); !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Errorf("Run: %v", err)
		}
		if _, err := policytest.Compare(t.Context(), p, prog, cases); !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Errorf("Compare before: %v", err)
		}
		if _, err := policytest.Compare(t.Context(), prog, p, cases); !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Errorf("Compare after: %v", err)
		}
	}
}

// A case that starts or stops failing differs, even when both sides refuse or
// the typed results are the same.
func TestCompareStopsFailing(t *testing.T) {
	t.Parallel()
	results := func(when string) string {
		return "id: pools\nstrategy: collect_all\nrules: [{id: a, when: '" + when + "', result: {type: pool, parameters: {n: 1}}}]\n"
	}
	effects := func(when string) string {
		return "id: access\ndefault: {effect: deny}\nrules: [{id: a, when: '" + when + "', result: {effect: allow}}]\n"
	}
	const fails, answers = `who == "x"`, `(who ?? "") == "x"`
	cases := []policytest.Case{{Name: "unknown", Input: map[string]any{}}}
	for name, policies := range map[string]func(string) string{"typed": results, "effects": effects} {
		for _, tt := range []struct {
			before, after      string
			starting, stopping int
		}{
			{fails, answers, 0, 1},
			{answers, fails, 1, 0},
			{fails, fails, 0, 0},
		} {
			got, err := policytest.Compare(t.Context(), program(t, policies(tt.before)), program(t, policies(tt.after)), cases)
			if err != nil {
				t.Fatal(err)
			}
			differs := tt.starting + tt.stopping
			if len(got.NewlyFailing) != tt.starting || len(got.NoLongerFailing) != tt.stopping || got.Different != differs || got.Equal() != (differs == 0) {
				t.Errorf("%s, %s to %s: %+v", name, tt.before, tt.after, got)
			}
		}
	}
}

func TestParseRefuses(t *testing.T) {
	t.Parallel()
	one := func(c string) string { return "apiVersion: policy/test/v1\ncases:\n  - " + c + "\n" }
	for name, data := range map[string]string{
		"yaml":              "a: &x 1",
		"no version":        "cases: [{name: a}]",
		"unknown field":     one("{name: a, expected: {effect: deny}}"),
		"unknown expect":    one("{name: a, expect: {efect: deny}}"),
		"unknown effect":    one("{name: a, expect: {effect: maybe}}"),
		"no cases":          "apiVersion: policy/test/v1",
		"no name":           one("{input: {}}"),
		"twice":             one("{name: a}\n  - {name: a}"),
		"bad error":         one("{name: a, expect: {error: deny}}"),
		"error and effect":  one("{name: a, expect: {error: indeterminate, effect: deny}}"),
		"empty expectation": one("{name: a, expect: {reasons: [a/b]}}"),
		"unquoted time":     one("{name: a, now: 2027-01-01T00:00:00Z}"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := policytest.ParseYAML([]byte(data)); !errors.Is(err, policytest.ErrInvalidSuite) {
				t.Errorf("ParseYAML: %v", err)
			}
		})
	}
}

// Expected parameters compare like those of a decision however they are written.
func TestParseNumbers(t *testing.T) {
	t.Parallel()
	s, err := policytest.ParseJSON([]byte(`{"apiVersion":"policy/test/v1","cases":[{"name":"a","expect":{"effect":"allow",
		"obligations":[{"type":"x","parameters":{"a":1.0,"b":[2,{"c":1.5}],"d":1e999,"e":"1"}}]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%v", s.Cases[0].Expect.Obligations[0].Parameters)
	if want := "map[a:1 b:[2 map[c:1.5]] d:1e999 e:1]"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func FuzzParseYAML(f *testing.F) {
	f.Add([]byte(suiteYAML))
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := policytest.ParseYAML(data)
		if err != nil && !errors.Is(err, policytest.ErrInvalidSuite) {
			t.Fatalf("error %v", err)
		}
		if err == nil && len(s.Cases) == 0 {
			t.Fatal("accepted a suite without cases")
		}
	})
}

func BenchmarkRun(b *testing.B) {
	s, err := policytest.ParseYAML([]byte(suiteYAML))
	if err != nil {
		b.Fatal(err)
	}
	prog := program(b, access)
	for b.Loop() {
		if _, err := policytest.Run(b.Context(), prog, s); err != nil {
			b.Fatal(err)
		}
	}
}
