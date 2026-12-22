package humakit_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

type extMembers struct {
	RequestID  string `json:"request_id" doc:"Request identifier"`
	RetryAfter int    `json:"retry_after_seconds,omitempty"`
}

// newExtAPI has one operation whose error carries the members in set. It uses
// huma's default config, so responses pass through the schema link
// transformer.
func newExtAPI(t *testing.T, set map[string]any) humatest.TestAPI {
	t.Helper()
	_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
	huma.Register(api, huma.Operation{OperationID: "fail", Method: http.MethodGet, Path: "/fail", Errors: []int{404}},
		func(context.Context, *struct{}) (*emptyOutput, error) {
			p := humakit.Problem(apperr.New(apperr.CodeNotFound, "no <thing>")) //nolint:contextcheck // Problem has no context to pass.
			for k, v := range set {
				if err := p.SetExtension(k, v); err != nil {
					return nil, err
				}
			}
			return nil, p
		})
	return api
}

func decodeObject(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return m
}

func TestExtensionsInResponse(t *testing.T) {
	t.Parallel()
	resp := newExtAPI(t, map[string]any{
		"request_id": "r-1",
		"retry":      map[string]any{"after": 3},
		"nothing":    nil,
	}).Get("/fail")
	got := decodeObject(t, resp.Body.Bytes())
	for _, k := range []string{"type", "title", "status", "code", "detail", "request_id", "retry", "nothing", "$schema"} {
		if _, ok := got[k]; !ok {
			t.Errorf("no member %q in %s", k, resp.Body)
		}
	}
	if got["request_id"] != "r-1" || got["detail"] != "no <thing>" || len(got) != 9 {
		t.Errorf("body = %s", resp.Body)
	}
}

func TestExtensionsUnsetKeepsOutput(t *testing.T) {
	t.Parallel()
	body := newExtAPI(t, nil).Get("/fail").Body.Bytes()
	want := []string{"$schema", "code", "detail", "status", "title", "type"}
	if got := slices.Sorted(maps.Keys(decodeObject(t, body))); !slices.Equal(got, want) {
		t.Errorf("members = %v, want %v", got, want)
	}
	b, err := json.Marshal(humakit.Problem(apperr.New(apperr.CodeNotFound, "x")))
	if err != nil {
		t.Fatal(err)
	}
	const plain = `{"type":"about:blank","title":"Not Found","status":404,"code":"not_found","detail":"x"}`
	if string(b) != plain {
		t.Errorf("JSON = %s", b)
	}
}

func TestSetExtensionRejects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, member string
		value        any
		wantName     bool
	}{
		{"empty", "", 1, true},
		{"type", "type", 1, true},
		{"title", "title", 1, true},
		{"status", "status", 1, true},
		{"detail", "detail", 1, true},
		{"instance", "instance", 1, true},
		{"code", "code", 1, true},
		{"errors", "errors", 1, true},
		{"schema", "$schema", 1, true},
		{"other case", "Title", 1, true},
		{"unencodable", "x", func() {}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := humakit.Problem(apperr.New(apperr.CodeNotFound, "x"))
			err := p.SetExtension(tc.member, tc.value)
			if err == nil || errors.Is(err, humakit.ErrExtensionName) != tc.wantName {
				t.Fatalf("err = %v", err)
			}
			if len(p.Extensions) != 0 {
				t.Errorf("Extensions = %v", p.Extensions)
			}
		})
	}
}

func TestExtensionRoundTrip(t *testing.T) {
	t.Parallel()
	var p humakit.ProblemError
	err := json.Unmarshal([]byte(`{"title":"Gone","status":410,"request_id":"r-2"}`), &p)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := p.Extension("request_id"); !ok || string(v) != `"r-2"` || p.Title != "Gone" {
		t.Errorf("request_id = %s, %v", v, ok)
	}
	if _, ok := p.Extension("title"); ok {
		t.Error("title is an extension")
	}
	if err := p.SetExtension("request_id", "r-3"); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(&p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), "request_id") != 1 || !strings.Contains(string(b), `"r-3"`) {
		t.Errorf("JSON = %s", b)
	}
}

func problemSchema(t *testing.T, api huma.API) []byte {
	t.Helper()
	b, err := json.Marshal(api.OpenAPI().Components.Schemas.Map())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDocumentExtensions(t *testing.T) {
	t.Parallel()
	api := newExtAPI(t, map[string]any{"request_id": "r"})
	before := string(problemSchema(t, api))
	if strings.Contains(before, "Extensions") || strings.Contains(before, "extension") {
		t.Errorf("undeclared schema mentions extensions: %s", before)
	}
	if err := humakit.DocumentExtensions[extMembers](api); err != nil {
		t.Fatal(err)
	}
	schema := api.OpenAPI().Components.Schemas.Map()["ProblemError"]
	b, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Properties["request_id"]["description"] != "Request identifier" ||
		doc.Properties["retry_after_seconds"]["type"] != "integer" || slices.Contains(doc.Required, "request_id") {
		t.Errorf("schema = %s", b)
	}
	// The documented schema accepts what the handler sends.
	var body any
	if err := json.Unmarshal(api.Get("/fail").Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	pb := huma.NewPathBuffer(nil, 0)
	res := &huma.ValidateResult{}
	huma.Validate(api.OpenAPI().Components.Schemas, schema, pb, huma.ModeReadFromServer, body, res)
	if len(res.Errors) > 0 {
		t.Errorf("validation: %v", res.Errors)
	}
}

func TestDocumentExtensionsErrors(t *testing.T) {
	t.Parallel()
	api := newExtAPI(t, nil)
	if err := humakit.DocumentExtensions[extMembers](api); err != nil {
		t.Fatal(err)
	}
	before := string(problemSchema(t, api))
	cases := []struct {
		name string
		add  func(huma.API) error
		want error
	}{
		{"declared twice", humakit.DocumentExtensions[extMembers], humakit.ErrExtensionName},
		{"reserved", humakit.DocumentExtensions[struct {
			Status string `json:"status"`
		}], humakit.ErrExtensionName},
		{"not a struct", humakit.DocumentExtensions[string], humakit.ErrInvalidOption},
		{"no members", humakit.DocumentExtensions[struct{}], humakit.ErrInvalidOption},
	}
	for _, tc := range cases {
		if err := tc.add(api); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if got := string(problemSchema(t, api)); got != before {
		t.Errorf("schema changed: %s", got)
	}
}
