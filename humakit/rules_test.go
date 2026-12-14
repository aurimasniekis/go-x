package humakit_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

type rule struct{ needs string }

func rulesAPI(t *testing.T, rules map[string]rule, check func(huma.Context, rule) error) humatest.TestAPI {
	t.Helper()
	_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
	humakit.RequireRules(api, rules, check)
	for _, op := range []struct{ id, path string }{{"open-op", "/open"}, {"admin-op", "/admin"}, {"ruleless-op", "/ruleless"}} {
		huma.Register(api, huma.Operation{OperationID: op.id, Method: http.MethodGet, Path: op.path},
			func(context.Context, *struct{}) (*emptyOutput, error) { return &emptyOutput{}, nil })
	}
	return api
}

func TestRequireRules(t *testing.T) {
	t.Parallel()
	rules := map[string]rule{"open-op": {}, "admin-op": {needs: "admin"}}
	check := func(_ huma.Context, r rule) error {
		switch r.needs {
		case "admin":
			return apperr.New(apperr.CodeMFARequired, "complete MFA")
		case "reauth":
			return apperr.New(apperr.CodeReauthRequired, "again")
		}
		return nil
	}
	cases := []struct {
		name   string
		path   string
		status int
		code   string
	}{
		{"rule passes", "/open", 204, ""},
		{"check refuses", "/admin", 401, "mfa_required"},
		{"no rule is refused", "/ruleless", 403, "forbidden"},
	}
	api := rulesAPI(t, rules, check)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := api.Get(tc.path)
			if resp.Code != tc.status {
				t.Fatalf("status = %d: %s", resp.Code, resp.Body)
			}
			if tc.code == "" {
				return
			}
			var p humakit.ProblemError
			if err := json.Unmarshal(resp.Body.Bytes(), &p); err != nil || p.Code != tc.code {
				t.Errorf("body = %s (%v)", resp.Body, err)
			}
			if ct := resp.Header().Get("Content-Type"); ct != "application/problem+json" {
				t.Errorf("Content-Type = %q", ct)
			}
		})
	}
}

func TestRequireRulesNilCheckAndHeaders(t *testing.T) {
	t.Parallel()
	rules := map[string]rule{"open-op": {}, "admin-op": {}}
	api := rulesAPI(t, rules, nil)
	if resp := api.Get("/admin"); resp.Code != 204 {
		t.Errorf("nil check status = %d", resp.Code)
	}
	limited := rulesAPI(t, rules, func(huma.Context, rule) error {
		return &apperr.Error{Code: apperr.CodeRateLimited, Message: "slow", RetryAfter: 30e9}
	})
	resp := limited.Get("/open")
	if resp.Code != 429 || resp.Header().Get("Retry-After") != "30" {
		t.Errorf("status = %d, Retry-After = %q", resp.Code, resp.Header().Get("Retry-After"))
	}
	broken := rulesAPI(t, rules, func(huma.Context, rule) error { return errors.New("db") })
	if resp := broken.Get("/open"); resp.Code != 500 {
		t.Errorf("unclassified status = %d", resp.Code)
	}
}

func TestMissingRules(t *testing.T) {
	t.Parallel()
	api := rulesAPI(t, map[string]rule{"open-op": {}}, nil)
	got := humakit.MissingRules(api, map[string]rule{"open-op": {}})
	want := []string{"admin-op", "ruleless-op"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MissingRules = %v, want %v", got, want)
	}
	if got := humakit.MissingRules(api, map[string]rule{"open-op": {}, "admin-op": {}, "ruleless-op": {}}); len(got) != 0 {
		t.Errorf("MissingRules = %v, want none", got)
	}
}

type Record struct{ A int }

type Wrapper[T any] struct{ V T }

func TestSchemaNamer(t *testing.T) {
	t.Parallel()
	local := humakit.NewSchemaNamer(reflect.TypeFor[Record]().PkgPath())
	cases := []struct {
		name  string
		namer func(reflect.Type, string) string
		typ   reflect.Type
		want  string
	}{
		{"foreign package prefixed", humakit.SchemaNamer, reflect.TypeFor[huma.ErrorDetail](), "HumaErrorDetail"},
		{"pointer", humakit.SchemaNamer, reflect.TypeFor[*huma.ErrorDetail](), "HumaErrorDetail"},
		{"local package unprefixed by namer without it", humakit.SchemaNamer, reflect.TypeFor[Record](), "Humakit_testRecord"},
		{"local package unprefixed", local, reflect.TypeFor[Record](), "Record"},
		{"humakit's own types unprefixed", humakit.SchemaNamer, reflect.TypeFor[humakit.Page[int]](), "PageInt"},
		{"builtin", humakit.SchemaNamer, reflect.TypeFor[int](), "Int"},
		{"already prefixed", humakit.SchemaNamer, reflect.TypeFor[humakit.ProblemError](), "ProblemError"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.namer(tc.typ, ""); got != tc.want {
				t.Errorf("name = %q, want %q", got, tc.want)
			}
		})
	}
}
