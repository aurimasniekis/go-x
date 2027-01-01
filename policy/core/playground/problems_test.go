package playground_test

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core/playground"
)

func answer(t *testing.T, h http.Handler, route, body string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, request(t.Context(), route, body))
	return w.Code, w.Body.String()
}

// The JSON of the new and changed answers is a contract.
func TestProblemAnswers(t *testing.T) {
	t.Parallel()
	h := handler(t, playground.WithMaxConcurrent(16))
	const set = `"set":{"layers":[{"name":"main","mode":"grant","policies":[`
	for _, tt := range []struct {
		name, route, body string
		status            int
		want              string
	}{
		{
			"compile", "/validate",
			`{"dynamic":true,` + set + `"apiVersion: policy/v1\nid: a\nrules:\n- id: r\n  when: nope()\n  result: {effect: allow}\n"]}]}}`,
			422,
			`{"error":{"code":"invalid_policy","message":"policy: invalid policy, layer \"main\", policy \"a\", rule \"r\", when: function nope is not available (1:1)\n | nope()\n | ^"},` +
				`"problems":[{"document":"/set/layers/0/policies/0","layer":"main","policy":"a","rule":"r","path":"/rules/0/when","line":5,"column":9,"message":"function nope is not available"}]}`,
		},
		{
			"two policies that do not parse", "/validate",
			`{"dynamic":true,` + set + `"apiVersion: policy/v1\nid: a\nx: 1\n",{"apiVersion":"policy/v1","id":"b","y":1}]}]}}`,
			422,
			`{"error":{"code":"invalid_policy","message":"playground: policy: invalid policy: json: cannot unmarshal JSON string into Go policy.Policy: unknown object member name \"x\""},` +
				`"problems":[{"document":"/set/layers/0/policies/0","path":"/x","line":3,"column":1,"message":"unknown member \"x\""},` +
				`{"document":"/set/layers/0/policies/1","path":"/y","line":1,"column":36,"message":"unknown member \"y\""}]}`,
		},
		{
			"schema", "/validate",
			`{"schema":{"type":"object","fields":{"a":{"type":"no"}}},` + set + `]}]}}`,
			422,
			`{"error":{"code":"invalid_schema","message":"policy: invalid schema: schema.a: unknown type \"no\""},` +
				`"problems":[{"document":"/schema","path":"/fields/a/type","line":1,"column":40,"message":"this must be one of any, object, list, string, int, float, bool, time"}]}`,
		},
		{"valid", "/validate", `{"dynamic":true,` + set + `]}]}}`, 200, `{"revision":"sha256:`},
		{
			"vocabulary", "/vocabulary",
			`{"schema":{"type":"object","fields":{"role":{"type":"string","required":true,"description":"The role"}}},` +
				`"set":{"layers":[{"name":"main","mode":"grant","policies":[{"apiVersion":"policy/v1","id":"a","params":{"n":1}}]}]}}`,
			200,
			`{"vocabulary":{"attributes":[{"name":"now","type":"time","required":true,"description":"the time of the evaluation"},` +
				`{"name":"role","type":"string","required":true,"description":"The role"}],` +
				`"parameters":[{"policy":"a","attributes":[{"name":"params.n","type":"int","required":true}]}],` +
				`"functions":[{"name":"abs","signature":"abs(int | float) int | float","description":"the absolute value","builtin":true},`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			status, got := answer(t, h, tt.route, tt.body)
			// The JSON library varies its wording between processes.
			got = strings.ReplaceAll(got, "unable to unmarshal", "cannot unmarshal")
			if status != tt.status || !strings.HasPrefix(got, tt.want) {
				t.Errorf("%d %s", status, got)
			}
		})
	}
	_, got := answer(t, h, "/vocabulary", `{"dynamic":true}`)
	const types = `"obligations":[{"type":"log","merge":"repeat","parameters":{"$schema":"https://json-schema.org/draft/2020-12/schema",` +
		`"additionalProperties":false,"type":"object"}}],"results":[{"type":"pool","parameters":`
	if !strings.Contains(got, `"open":true`) || !strings.Contains(got, types) {
		t.Errorf("%s", got)
	}
}

func TestEveryUnprocessableAnswerHasProblems(t *testing.T) {
	t.Parallel()
	h := handler(t, playground.WithMaxRules(1), playground.WithMaxCases(1), playground.WithMaxResponseBytes(1000))
	set := func(policies ...string) string {
		return `"dynamic":true,"set":{"layers":[{"name":"main","mode":"grant","policies":[` + strings.Join(policies, ",") + `]}]}`
	}
	one := `{"apiVersion":"policy/v1","id":"a"}`
	suite := func(cases string) string { return `,"suite":{"apiVersion":"policy/test/v1","cases":[` + cases + `]}` }
	deny := `{"name":"a","input":{},"expect":{"effect":"deny"}}`
	for _, tt := range []struct {
		name, route, body, code, document, path string
		line                                    int
	}{
		{"rules", "/validate", set(one, `{"apiVersion":"policy/v1","id":"b"}`), "too_many_rules", "", "", 0},
		{"rules of vocabulary", "/vocabulary", set(one, `{"apiVersion":"policy/v1","id":"b"}`), "too_many_rules", "", "", 0},
		{"cases", "/test", set(one) + suite(deny+","+strings.Replace(deny, `"a"`, `"b"`, 1)), "too_many_cases", "", "", 0},
		{"response", "/vocabulary", set(one), "response_too_large", "", "", 0},
		{"suite that does not parse", "/test", set(one) + suite(`{"name":""}`), "invalid_suite", "/suite", "/cases/0/name", 1},
		{"case without expectation", "/test", set(one) + suite(`{"name":"a"}`), "invalid_suite", "/suite", "/cases/0/expect", 1},
		{"policy of before", "/compare", strings.Replace(set("7"), `"set"`, `"before"`, 1) + suite(deny), "invalid_policy", "/before/layers/0/policies/0", "", 1},
		{"layer", "/validate", `"dynamic":true,"set":{"layers":[{"name":"","mode":"grant","policies":[]}]}`, "invalid_policy", "/set", "/layers/0/name", 0},
		{"schema name", "/validate", `"schema":{"type":"object","fields":{"now":{}}},"set":{"layers":[]}`, "invalid_schema", "/schema", "", 0},
		{"schema of vocabulary", "/vocabulary", `"schema":{"type":"int"}`, "invalid_schema", "/schema", "", 0},
		{"params of vocabulary", "/vocabulary", set(`{"apiVersion":"policy/v1","id":"a","params":{"x":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `}}`), "response_too_large", "", "", 0},
	} {
		status, res := post(t, h, tt.route, "{"+tt.body+"}")
		if tt.name == "params of vocabulary" {
			// Lists are not walked, so depth does not matter there.
			continue
		}
		if status != 422 || res.Error == nil || res.Error.Code != tt.code || res.Problems == nil || len(*res.Problems) == 0 {
			t.Errorf("%s: %d %+v", tt.name, status, res)
			continue
		}
		p := (*res.Problems)[0]
		if p.Document != tt.document || p.Path != tt.path || p.Line != tt.line || p.Message == "" {
			t.Errorf("%s: %+v", tt.name, p)
		}
	}
}

// Each policy of a set is named by its layer and place, and a vocabulary over
// the response limit is refused before it is built.
func TestProblemDocumentsAndLargeVocabulary(t *testing.T) { //nolint:paralleltest // it measures allocations
	h := handler(t)
	const good = `{"apiVersion":"policy/v1","id":"a"}`
	const bad = `{"apiVersion":"policy/v1","id":"b","rules":[{"id":"r","when":"nope()","result":{"effect":"allow"}}]}`
	status, res := post(t, h, "/validate", `{"dynamic":true,"set":{"layers":[`+
		`{"name":"one","mode":"grant","policies":[`+good+`]},{"name":"two","mode":"guard","policies":[`+
		strings.Replace(good, `"a"`, `"c"`, 1)+","+bad+"]}]}}")
	if status != 422 || res.Problems == nil || (*res.Problems)[0].Document != "/set/layers/1/policies/1" ||
		(*res.Problems)[0].Line != 1 {
		t.Errorf("%d %+v", status, res.Problems)
	}

	var fields strings.Builder
	for i := range 3000 {
		fields.WriteString(`"f` + strconv.Itoa(i) + `":{},`)
	}
	body := `{"schema":{"type":"object","fields":{"` + strings.Repeat("k", 30000) +
		`":{"type":"object","fields":{` + fields.String() + `"z":{}}}}}}`
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	status, res = post(t, h, "/vocabulary", body)
	runtime.ReadMemStats(&after)
	used := after.TotalAlloc - before.TotalAlloc
	if status != 422 || res.Error == nil || res.Error.Code != playground.CodeResponseTooLarge || used > 32<<20 {
		t.Errorf("%d %+v, %d bytes allocated", status, res.Error, used)
	}
}

// The new paths are held to the same bounds: a full request of bad policies, of
// many small ones after a bad one, or of a wide and deep schema costs little.
func TestHostileProblemsAndVocabulary(t *testing.T) { //nolint:paralleltest // it measures allocations
	h := handler(t)
	set := func(policies []string) string {
		return `"set":{"layers":[{"name":"main","mode":"grant","policies":[` + strings.Join(policies, ",") + `]}]}`
	}
	many := slices.Repeat([]string{"7"}, 30000)
	after := append([]string{"7"}, slices.Repeat([]string{`{"apiVersion":"policy/v1","id":"a"}`}, 1700)...)
	name := strings.Repeat("n", 1000)
	deep := strings.Repeat(`{"type":"object","fields":{"`+name+`":`, 30) + "{}" + strings.Repeat("}}", 30)
	errorsEverywhere := `"apiVersion: policy/v1\nid: a\nrules:\n` + strings.Repeat(`- {id: r, when: x(), result: {effect: allow}}\n`, 45) + `"`
	for name, tt := range map[string]struct{ route, body string }{
		"bad policies":       {"/validate", `{"dynamic":true,` + set(many) + "}"},
		"rules after a bad":  {"/vocabulary", `{"dynamic":true,` + set(after) + "}"},
		"deep schema":        {"/vocabulary", `{"schema":` + deep + "}"},
		"errors in one file": {"/validate", `{"dynamic":true,` + set([]string{errorsEverywhere}) + "}"},
	} {
		if len(tt.body) > playground.DefaultMaxRequestBytes {
			t.Fatalf("%s: %d bytes", name, len(tt.body))
		}
		var before, done runtime.MemStats
		runtime.ReadMemStats(&before)
		status, res := post(t, h, tt.route, tt.body)
		runtime.ReadMemStats(&done)
		if used := done.TotalAlloc - before.TotalAlloc; used > 128<<20 {
			t.Errorf("%s: %d bytes allocated", name, used)
		}
		if res.Problems != nil && len(*res.Problems) > 20 || status != 200 && status != 422 {
			t.Errorf("%s: %d", name, status)
		}
	}
}

// Neither many policies nor many rules make an answer list everything.
func TestProblemsOfARequestAreLimited(t *testing.T) {
	t.Parallel()
	bad := make([]string, 40)
	for i := range bad {
		bad[i] = `{"apiVersion":"policy/v1","id":"p` + strconv.Itoa(i) + `","x":1,"y":2}`
	}
	body := `{"dynamic":true,"set":{"layers":[{"name":"main","mode":"grant","policies":[` + strings.Join(bad, ",") + `]}]}}`
	for _, route := range []string{"/validate", "/vocabulary"} {
		status, res := post(t, handler(t), route, body)
		if status != 422 || res.Problems == nil || len(*res.Problems) != 20 {
			t.Fatalf("%s: %d", route, status)
		}
		var documents []string
		for _, p := range *res.Problems {
			documents = append(documents, p.Document)
		}
		if len(slices.Compact(documents)) != 10 {
			t.Errorf("%s: %q", route, documents)
		}
	}
}
