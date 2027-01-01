package playground_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/playground"
)

func handler(tb testing.TB, opts ...playground.Option) *playground.Handler {
	tb.Helper()
	base := []playground.Option{
		playground.WithObligationType("log", nil, policy.Repeat),
		playground.WithResultType("pool", &policy.Schema{Type: policy.TypeObject, Open: true}),
	}
	h, err := playground.New(append(base, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	return h
}

func do(tb testing.TB, h http.Handler, r *http.Request) (int, playground.Response) {
	tb.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var res playground.Response
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		tb.Fatalf("status %d, body %q: %v", w.Code, w.Body, err)
	}
	return w.Code, res
}

func request(ctx context.Context, route, body string) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func post(tb testing.TB, h http.Handler, route string, body any) (int, playground.Response) {
	tb.Helper()
	b, ok := body.(string)
	if !ok {
		data, err := json.Marshal(body)
		if err != nil {
			tb.Fatal(err)
		}
		b = string(data)
	}
	return do(tb, h, request(tb.Context(), route, b))
}

type m = map[string]any

const yamlPolicy = `apiVersion: policy/v1
id: access
default: {effect: deny}
rules:
  - id: alice
    when: who == "alice"
    result: {effect: allow, obligations: [{type: log}]}
`

var schema = m{"type": "object", "fields": m{"who": m{"type": "string"}}}

func set(policies ...any) m {
	return m{"layers": []any{m{"name": "main", "mode": "grant", "policies": policies}}}
}

// one is a policy with one allow rule per condition.
func one(id string, when ...string) m {
	rules := make([]any, len(when))
	for i, w := range when {
		rules[i] = m{"id": "r" + strconv.Itoa(i), "when": w, "result": m{"effect": "allow"}}
	}
	return m{"apiVersion": "policy/v1", "id": id, "rules": rules}
}

func suite(cases ...any) m { return m{"apiVersion": "policy/test/v1", "cases": cases} }

func TestRoutes(t *testing.T) {
	t.Parallel()
	h := handler(t)
	allow := m{"name": "alice", "input": m{"who": "alice"}, "expect": m{"effect": "allow", "obligations": []any{m{"type": "log"}}}}

	status, res := post(t, h, "/validate", m{"set": set(yamlPolicy), "schema": schema})
	if status != http.StatusOK || !strings.HasPrefix(res.Revision, "sha256:") || res.Error != nil {
		t.Errorf("validate: %d %+v", status, res)
	}
	status, res = post(t, h, "/evaluate", m{"set": set(yamlPolicy), "schema": schema, "input": m{"who": "alice"}})
	if status != http.StatusOK || res.Decision == nil || res.Decision.Effect != policy.EffectAllow {
		t.Errorf("evaluate: %d %+v", status, res)
	}
	status, res = post(t, h, "/explain", m{"set": set(yamlPolicy), "schema": schema, "input": m{"who": "bob"}})
	if status != http.StatusOK || res.Trace == nil || res.Decision.Effect != policy.EffectDeny || len(res.Trace.Layers) != 1 {
		t.Errorf("explain: %d %+v", status, res)
	}
	status, res = post(t, h, "/test", m{"set": set(yamlPolicy), "schema": schema, "suite": suite(allow)})
	if status != http.StatusOK || res.Report == nil || !res.Report.Passed() || len(res.Report.Coverage) != 2 {
		t.Errorf("test: %d %+v", status, res)
	}
	status, res = post(t, h, "/compare", m{
		"before": set(yamlPolicy), "after": set(one("access", `who == "bob"`)), "schema": schema,
		"suite": suite(allow, m{"name": "bob", "input": m{"who": "bob"}}),
	})
	c := res.Comparison
	if status != http.StatusOK || c == nil || len(c.NewlyAllowed) != 1 || len(c.NewlyDenied) != 1 || len(c.ObligationsChanged) != 1 {
		t.Errorf("compare: %d %+v", status, res)
	}
}

// An input the policies cannot decide is a result of trying them, not a failure
// of the request.
func TestEvaluationErrors(t *testing.T) {
	t.Parallel()
	h := handler(t)
	for code, input := range map[string]m{"invalid_input": {"other": 1}, "indeterminate": {}} {
		for _, route := range []string{"/evaluate", "/explain"} {
			status, res := post(t, h, route, m{"set": set(yamlPolicy), "schema": schema, "input": input, "now": "2027-01-01T00:00:00Z"})
			if status != http.StatusOK || res.Error == nil || res.Error.Code != code || res.Decision != nil || (res.Trace != nil) != (route == "/explain") {
				t.Errorf("%s %s: %d %+v", route, code, status, res)
			}
		}
	}
}

func TestDynamicAndNow(t *testing.T) {
	t.Parallel()
	h := handler(t, playground.WithClock(func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }))
	body := m{"set": set(one("p", `now.Year() == 0 or now > date("2026-12-31") and n == 2`)), "dynamic": true, "input": m{"n": 2}}
	if status, res := post(t, h, "/evaluate", body); status != http.StatusUnprocessableEntity {
		t.Errorf("a method call compiled: %d %+v", status, res)
	}
	body["set"] = set(one("p", `now > date("2026-12-31") and n % 2 == 0`))
	if status, res := post(t, h, "/evaluate", body); status != http.StatusOK || res.Decision.Effect != policy.EffectAllow {
		t.Errorf("clock: %d %+v %+v", status, res.Decision, res.Error)
	}
	body["now"] = "2026-01-01T00:00:00Z"
	if _, res := post(t, h, "/evaluate", body); res.Decision.Effect != policy.EffectDeny {
		t.Errorf("now of the request: %+v", res.Decision)
	}
}

// Nothing of an application can be reached: there are only the declarations the
// handler was given and, if enabled, the pure standard functions.
func TestNoApplicationFunctions(t *testing.T) {
	t.Parallel()
	glob := m{"set": set(one("p", `glob("a*", who)`)), "schema": schema}
	for _, when := range []string{`lookup(who)`, `who.Secret()`, `$env`} {
		if status, res := post(t, handler(t), "/validate", m{"set": set(one("p", when)), "schema": schema}); status != http.StatusUnprocessableEntity || res.Error.Code != playground.CodeInvalidPolicy {
			t.Errorf("%s: %d %+v", when, status, res)
		}
	}
	if status, _ := post(t, handler(t), "/validate", glob); status != http.StatusUnprocessableEntity {
		t.Errorf("standard functions are on by default: %d", status)
	}
	if status, _ := post(t, handler(t, playground.WithStandardFunctions(policy.FuncGlob)), "/validate", glob); status != http.StatusOK {
		t.Errorf("enabled glob: %d", status)
	}
}

// Credentials of a caller change nothing, nothing is set on the client, and no
// request changes what a later one gets.
func TestNoCredentialsOrState(t *testing.T) {
	t.Parallel()
	h := handler(t)
	body := `{"set":{"layers":[{"name":"main","mode":"grant","policies":[{"apiVersion":"policy/v1","id":"p","default":{"effect":"allow"}}]}]},"dynamic":true,"input":{}}`
	send := func(headers map[string]string, b string) (string, http.Header) {
		r := request(t.Context(), "/explain", b)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var res playground.Response
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		if res.Decision == nil {
			return w.Body.String(), w.Header()
		}
		return res.Decision.Effect.String() + res.Revision, w.Header()
	}
	first, header := send(nil, body)
	send(nil, strings.Replace(body, `"allow"`, `"deny"`, 1))
	again, _ := send(map[string]string{"Authorization": "Bearer x", "Cookie": "session=x"}, body)
	if first != again || !strings.HasPrefix(first, "allow") {
		t.Errorf("first %q, again %q", first, again)
	}
	for name, want := range map[string]string{"Set-Cookie": "", "Access-Control-Allow-Origin": "", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"} {
		if got := header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// The code a request runs in imports nothing that reads files, opens
// connections, starts processes or logs.
func TestImportsNothingWithSideEffects(t *testing.T) {
	t.Parallel()
	banned := []string{"os", "os/exec", "net", "syscall", "log", "log/slog", "database/sql", "plugin", "unsafe"}
	files := 0
	for _, dir := range []string{".", "..", "../policytest", "../internal/document", "../internal/exprvm"} {
		names, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, err := os.ReadFile(filepath.Clean(name))
			if err != nil {
				t.Fatal(err)
			}
			f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			files++
			for _, imp := range f.Imports {
				if path := strings.Trim(imp.Path.Value, `"`); slices.Contains(banned, path) {
					t.Errorf("%s imports %s", name, path)
				}
			}
		}
	}
	if files < 15 {
		t.Errorf("only %d files were read", files)
	}
}

func TestSizeLimits(t *testing.T) {
	t.Parallel()
	many := make([]string, 51)
	for i := range many {
		many[i] = "true"
	}
	cases := make([]any, 3)
	for i := range cases {
		cases[i] = m{"name": strconv.Itoa(i), "input": m{}, "expect": m{"effect": "deny"}}
	}
	body := func(p ...any) m { return m{"set": set(p...), "schema": schema} }
	tests := []struct {
		name   string
		opts   []playground.Option
		route  string
		body   any
		status int
		code   string
	}{
		{"request", nil, "/validate", strings.Repeat(" ", playground.DefaultMaxRequestBytes+1), 413, playground.CodeRequestTooLarge},
		{"rules of a policy", nil, "/validate", body(one("p", many...)), 422, playground.CodeInvalidPolicy},
		{"rules of a set", []playground.Option{playground.WithMaxRules(3)}, "/validate", body(one("p", "true", "true"), one("q", "true", "true")), 422, playground.CodeTooManyRules},
		{"empty policies", []playground.Option{playground.WithMaxRules(2)}, "/validate", body(one("a"), one("b"), one("c")), 422, playground.CodeTooManyRules},
		{"defaults", []playground.Option{playground.WithMaxRules(1)}, "/validate", body(m{"apiVersion": "policy/v1", "id": "p", "default": m{"effect": "deny"}, "rules": one("p", "true")["rules"]}), 422, playground.CodeTooManyRules},
		{"cases", []playground.Option{playground.WithMaxCases(2)}, "/test", m{"set": set(yamlPolicy), "schema": schema, "suite": suite(cases...)}, 422, playground.CodeTooManyCases},
		{"response", []playground.Option{playground.WithMaxResponseBytes(100)}, "/explain", m{"set": set(yamlPolicy), "schema": schema, "input": m{"who": "a"}}, 422, playground.CodeResponseTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			status, res := post(t, handler(t, tt.opts...), tt.route, tt.body)
			if status != tt.status || res.Error == nil || res.Error.Code != tt.code {
				t.Errorf("got %d %+v", status, res.Error)
			}
		})
	}
}

// Input over the playground's limits never reaches the policies.
func TestInputLimits(t *testing.T) {
	t.Parallel()
	h := handler(t)
	for name, input := range map[string]m{
		"string": {"v": strings.Repeat("a", 1025)},
		"list":   {"v": make([]int, 101)},
		"bytes":  {"v": slices.Repeat([]string{strings.Repeat("a", 1000)}, 20)},
	} {
		_, res := post(t, h, "/evaluate", m{"set": set(one("p", "true")), "dynamic": true, "input": input})
		if res.Error == nil || res.Error.Code != "invalid_input" {
			t.Errorf("%s: %+v", name, res)
		}
	}
	// WithLimits changes only the fields it sets.
	h = handler(t, playground.WithLimits(policy.Limits{MaxString: 2000}))
	_, res := post(t, h, "/evaluate", m{"set": set(one("p", "true")), "dynamic": true, "input": m{"v": strings.Repeat("a", 1025)}})
	if res.Error != nil {
		t.Errorf("raised limit: %+v", res.Error)
	}
	_, res = post(t, h, "/evaluate", m{"set": set(one("p", "true")), "dynamic": true, "input": m{"v": make([]int, 101)}})
	if res.Error == nil {
		t.Error("the other limits were dropped")
	}
}

func rules(n int, when string) []string { return slices.Repeat([]string{when}, n) }

// Hostile policies are refused when compiled, or cost a bounded amount to run.
// Not parallel: it measures what a request allocates.
func TestHostilePolicies(t *testing.T) { //nolint:paralleltest // measures allocations of the process
	long := strings.Repeat("a", 1000)
	list := slices.Repeat([]string{long}, 15)
	numbers := make([]int, 100)
	concat := "len(" + strings.TrimSuffix(strings.Repeat("s + ", 20), " + ") + ") > 0"
	table := strings.Repeat("[", 7) + strings.Repeat("]", 7)
	dynamic := func(input m, p ...any) m { return m{"set": set(p...), "dynamic": true, "input": input} }
	tests := []struct {
		name   string
		body   m
		route  string
		status int
		code   string // of a refusal or of the evaluation
	}{
		{"range", dynamic(m{}, one("p", "len(1..1000000000) > 0")), "/evaluate", 422, playground.CodeInvalidPolicy},
		{"deep loops", dynamic(m{}, one("p", "all(a, all(a, all(a, true)))")), "/evaluate", 422, playground.CodeInvalidPolicy},
		{"loops over the budget", dynamic(m{}, one("p", rules(50, "all(a, all(a, # > 0))")...)), "/evaluate", 422, playground.CodeInvalidPolicy},
		{"concatenation in a loop", dynamic(m{}, one("p", "all(a, "+concat+")")), "/evaluate", 422, playground.CodeInvalidPolicy},
		{"patterns over the budget", dynamic(m{}, one("p", rules(50, `s matches "(a?){200}b$"`)...)), "/evaluate", 422, playground.CodeInvalidPolicy},
		{"long expression", dynamic(m{}, one("p", "true"+strings.Repeat(" ", 1100))), "/evaluate", 422, playground.CodeInvalidPolicy},
		{"many nodes", dynamic(m{}, one("p", strings.Repeat("!", 250)+"true")), "/evaluate", 422, playground.CodeInvalidPolicy},
		{"yaml aliases", dynamic(m{}, "a: &a [x, x]\nb: &b [*a, *a]\n"), "/evaluate", 422, playground.CodeInvalidPolicy},
		// Accepted ones stay small.
		{"concatenation", dynamic(m{"s": long}, one("p", rules(1, concat)...)), "/explain", 200, ""},
		{"patterns", dynamic(m{"s": long}, one("p", rules(4, `s matches "(a|b)*c(d|e)+$"`)...)), "/evaluate", 200, ""},
		{"loop over text", dynamic(m{"a": list}, one("p", `any(a, lower(#) matches "x$")`)), "/explain", 200, ""},
		{"deep equality", dynamic(m{"a": table, "b": numbers}, one("p", rules(50, "b == b and a == a")...)), "/evaluate", 200, ""},
		// Every rule of a trace repeats the values it reads.
		{"trace of a large input", dynamic(m{"a": list}, one("p", rules(50, "len(a) == 0")...), one("q", rules(50, "len(a) == 0")...)), "/explain", 422, playground.CodeResponseTooLarge},
	}
	h := handler(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			status, res := post(t, h, tt.route, tt.body)
			runtime.ReadMemStats(&after)
			code := ""
			if res.Error != nil {
				code = res.Error.Code
			}
			if status != tt.status || code != tt.code {
				t.Errorf("got %d %+v", status, res.Error)
			}
			used := (after.TotalAlloc - before.TotalAlloc) >> 20
			t.Logf("%d MiB allocated", used)
			if used > 64 {
				t.Errorf("%d MiB allocated", used)
			}
		})
	}
}

// Typed results can be much larger than the request, once for each case. A run
// stops when they are over what an answer may hold.
// Not parallel: it measures what a request allocates.
func TestLargeResultsOverCases(t *testing.T) { //nolint:paralleltest // measures allocations of the process
	big := slices.Repeat([]any{make([]int, 100)}, 18)
	computes := make([]any, 50)
	for i := range computes {
		computes[i] = m{"id": "r" + strconv.Itoa(i), "result": m{"type": "pool", "compute": m{"v": "params.a"}}}
	}
	typed := func(id string) m {
		return m{"apiVersion": "policy/v1", "id": id, "strategy": "collect_all", "params": m{"a": big}, "rules": computes}
	}
	cases := make([]any, 50)
	for i := range cases {
		cases[i] = m{"name": strconv.Itoa(i), "input": m{}, "expect": m{"results": []any{m{"type": "pool"}}}}
	}
	large := set(typed("p"), typed("q"))
	empty := set(m{"apiVersion": "policy/v1", "id": "z", "strategy": "collect_all"})
	h := handler(t, playground.WithTimeout(time.Minute))
	for route, body := range map[string]m{
		"/test":    {"set": large, "dynamic": true, "suite": suite(cases...)},
		"/compare": {"before": large, "after": empty, "dynamic": true, "suite": suite(cases...)},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		status, res := post(t, h, route, body)
		runtime.ReadMemStats(&after)
		if status != http.StatusUnprocessableEntity || res.Error.Code != playground.CodeResponseTooLarge {
			t.Errorf("%s: %d %+v", route, status, res.Error)
		}
		used := (after.TotalAlloc - before.TotalAlloc) >> 20
		t.Logf("%s: %d MiB allocated", route, used)
		if used > 128 {
			t.Errorf("%s: %d MiB allocated", route, used)
		}
	}
}

// A request that runs out of time gets no result, wherever it was.
func TestDeadline(t *testing.T) {
	t.Parallel()
	slow := suite(m{"name": "a", "input": m{"who": "a"}, "expect": m{"effect": "deny"}})
	for route, body := range map[string]m{
		"/evaluate": {"set": set(yamlPolicy), "schema": schema, "input": m{"who": "alice"}},
		"/explain":  {"set": set(yamlPolicy), "schema": schema, "input": m{"who": "alice"}},
		"/test":     {"set": set(yamlPolicy), "schema": schema, "suite": slow},
		"/compare":  {"before": set(yamlPolicy), "after": set(yamlPolicy), "schema": schema, "suite": slow},
	} {
		t.Run(route[1:], func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// The clock is read after compiling; under synctest its sleep
				// passes the deadline at once.
				h := handler(t, playground.WithTimeout(time.Second), playground.WithClock(func() time.Time {
					time.Sleep(2 * time.Second)
					return time.Now()
				}))
				status, res := post(t, h, route, body)
				if status != http.StatusServiceUnavailable || res.Error.Code != playground.CodeDeadline || res.Decision != nil || res.Report != nil {
					t.Errorf("got %d %+v", status, res)
				}
			})
		})
	}
}

// A context that has ended stops a request before it compiles.
func TestCanceledRequest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	status, res := do(t, handler(t), request(ctx, "/validate", `{"dynamic":true,"set":{"layers":[{"name":"main","mode":"grant","policies":[{"apiVersion":"policy/v1","id":"p"}]}]}}`))
	if status != http.StatusServiceUnavailable || res.Error.Code != playground.CodeDeadline {
		t.Errorf("got %d %+v", status, res)
	}
}

func TestBusy(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	h := handler(t, playground.WithMaxConcurrent(1), playground.WithClock(func() time.Time {
		entered <- struct{}{}
		<-release
		return time.Time{}
	}))
	body := `{"dynamic":true,"input":{},"set":{"layers":[]}}`
	first := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(first, request(t.Context(), "/evaluate", body))
	}()
	<-entered
	w := httptest.NewRecorder()
	h.ServeHTTP(w, request(t.Context(), "/evaluate", body))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("second request: %d %s", w.Code, w.Body)
	}
	close(release)
	<-done
	if first.Code != http.StatusOK {
		t.Errorf("first request: %d %s", first.Code, first.Body)
	}
	if status, _ := post(t, h, "/validate", m{"dynamic": true, "set": m{"layers": []any{}}}); status != http.StatusOK {
		t.Errorf("the slot was not freed: %d", status)
	}
}

func TestBadRequests(t *testing.T) {
	t.Parallel()
	valid := set(yamlPolicy)
	tests := []struct {
		name, route string
		body        any
		status      int
		code        string
	}{
		{"not JSON", "/validate", "{", 400, playground.CodeBadRequest},
		{"unknown member", "/validate", `{"sets":{}}`, 400, playground.CodeBadRequest},
		{"no schema", "/validate", m{"set": valid}, 400, playground.CodeBadRequest},
		{"schema and dynamic", "/validate", m{"set": valid, "schema": schema, "dynamic": true}, 400, playground.CodeBadRequest},
		{"no set", "/validate", m{"dynamic": true}, 400, playground.CodeBadRequest},
		{"no suite", "/test", m{"set": valid, "schema": schema}, 400, playground.CodeBadRequest},
		{"compare without before", "/compare", m{"after": valid, "schema": schema, "suite": suite(m{"name": "a"})}, 400, playground.CodeBadRequest},
		{"compare without after", "/compare", m{"before": valid, "schema": schema, "suite": suite(m{"name": "a"})}, 400, playground.CodeBadRequest},
		{"compare without schema", "/compare", m{"before": valid, "after": valid, "suite": suite(m{"name": "a"})}, 400, playground.CodeBadRequest},
		{"compare without suite", "/compare", m{"before": valid, "after": valid, "schema": schema}, 400, playground.CodeBadRequest},
		{"bad schema", "/validate", m{"set": valid, "schema": m{"type": "map"}}, 422, playground.CodeInvalidSchema},
		{"schema not an object", "/validate", m{"set": valid, "schema": m{"type": "string"}}, 422, playground.CodeInvalidSchema},
		{"bad JSON policy", "/validate", m{"set": set(m{"id": "p"}), "dynamic": true}, 422, playground.CodeInvalidPolicy},
		{"bad YAML policy", "/validate", m{"set": set("id: ["), "dynamic": true}, 422, playground.CodeInvalidPolicy},
		{"bad suite", "/test", m{"set": valid, "schema": schema, "suite": m{}}, 422, playground.CodeInvalidSuite},
		{"suite without expectation", "/test", m{"set": valid, "schema": schema, "suite": suite(m{"name": "a"})}, 422, playground.CodeInvalidSuite},
		{"test with a bad set", "/test", m{"set": set("x"), "schema": schema, "suite": suite(m{"name": "a"})}, 422, playground.CodeInvalidPolicy},
		{"evaluate a bad set", "/evaluate", m{"set": set("x"), "schema": schema}, 422, playground.CodeInvalidPolicy},
		{"explain a bad set", "/explain", m{"set": set("x"), "schema": schema}, 422, playground.CodeInvalidPolicy},
		{"compare a bad set", "/compare", m{"before": valid, "after": set("x"), "schema": schema, "suite": suite(m{"name": "a"})}, 422, playground.CodeInvalidPolicy},
	}
	// The subtests share it, so it has room for all of them.
	h := handler(t, playground.WithMaxConcurrent(len(tests)))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			status, res := post(t, h, tt.route, tt.body)
			if status != tt.status || res.Error == nil || res.Error.Code != tt.code {
				t.Errorf("got %d %+v", status, res.Error)
			}
		})
	}
}

func TestTransport(t *testing.T) {
	t.Parallel()
	h := handler(t)
	for _, contentType := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
		r := request(t.Context(), "/validate", "{}")
		r.Header.Set("Content-Type", contentType)
		if status, res := do(t, h, r); status != http.StatusUnsupportedMediaType || res.Error.Code != playground.CodeBadRequest {
			t.Errorf("%q: %d", contentType, status)
		}
	}
	broken := request(t.Context(), "/validate", "")
	broken.Body = io.NopCloser(iotest.ErrReader(errors.New("gone")))
	if status, _ := do(t, h, broken); status != http.StatusBadRequest {
		t.Errorf("broken body: %d", status)
	}
	for _, tt := range []struct {
		method, path string
		status       int
	}{{http.MethodGet, "/validate", 405}, {http.MethodOptions, "/validate", 405}, {http.MethodPost, "/", 404}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, http.NoBody))
		if w.Code != tt.status {
			t.Errorf("%s %s: %d", tt.method, tt.path, w.Code)
		}
	}
	mounted := http.StripPrefix("/playground", h)
	if status, _ := post(t, mounted, "/playground/validate", m{"dynamic": true, "set": m{"layers": []any{}}}); status != http.StatusOK {
		t.Errorf("mounted: %d", status)
	}
}

func TestNewRefuses(t *testing.T) {
	t.Parallel()
	for name, opt := range map[string]playground.Option{
		"timeout":     playground.WithTimeout(0),
		"concurrency": playground.WithMaxConcurrent(0),
		"request":     playground.WithMaxRequestBytes(1<<20 + 1),
		"response":    playground.WithMaxResponseBytes(-1),
		"rules":       playground.WithMaxRules(0),
		"cases":       playground.WithMaxCases(0),
		"clock":       playground.WithClock(nil),
		"limits":      playground.WithLimits(policy.Limits{MaxSteps: -1}),
		"obligation":  playground.WithObligationType("Bad Name", nil, policy.Repeat),
		"function":    playground.WithStandardFunctions("exec"),
	} {
		if _, err := playground.New(opt); !errors.Is(err, playground.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := playground.New(); err != nil {
		t.Error(err)
	}
}

func FuzzHandler(f *testing.F) {
	f.Add("validate", `{"dynamic":true,"set":{"layers":[{"name":"main","mode":"grant","policies":["apiVersion: policy/v1\nid: p\n"]}]}}`)
	f.Add("explain", `{"dynamic":true,"input":{"a":[1]},"set":{"layers":[]}}`)
	f.Add("compare", `{"dynamic":true,"before":{"layers":[]},"after":{"layers":[]},"suite":{"apiVersion":"policy/test/v1","cases":[{"name":"a","input":{}}]}}`)
	h := handler(f)
	f.Fuzz(func(t *testing.T, route, body string) {
		if !slices.Contains([]string{"validate", "evaluate", "explain", "test", "compare"}, route) {
			return
		}
		status, res := post(t, h, "/"+route, body)
		if status == http.StatusInternalServerError || status != http.StatusOK && res.Error == nil {
			t.Fatalf("status %d, %+v", status, res)
		}
	})
}

// BenchmarkHostile is the accepted request that cost the most of those tried.
func BenchmarkHostile(b *testing.B) {
	h := handler(b)
	body := m{"set": set(one("p", rules(4, `s matches "(a|b)*c(d|e)+$"`)...)), "dynamic": true, "input": m{"s": strings.Repeat("a", 1000)}}
	for b.Loop() {
		if status, _ := post(b, h, "/evaluate", body); status != http.StatusOK {
			b.Fatal(status)
		}
	}
}
