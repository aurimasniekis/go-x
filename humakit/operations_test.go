package humakit_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

type perm string

func (p perm) String() string { return string(p) }

type itemInput struct {
	Body struct {
		Name string `json:"name" minLength:"3"`
	}
}

type callerKey struct{}

// authorize lets a caller through when the X-Perm header holds the
// permission, or holds anything for a signed-in rule.
func authorize(ctx context.Context, permission string) error {
	have, _ := ctx.Value(callerKey{}).(string)
	switch {
	case have == "":
		return apperr.New(apperr.CodeUnauthenticated, "sign in")
	case have == "broken":
		return errors.New("secret store failure")
	case permission != "" && have != permission:
		return apperr.New(apperr.CodeForbidden, "not allowed")
	}
	return nil
}

func newOps(t *testing.T) (humatest.TestAPI, *humakit.Operations) {
	t.Helper()
	_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
	api.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithValue(ctx, callerKey{}, ctx.Header("X-Perm")))
	})
	ops, err := humakit.NewOperations(api, authorize)
	if err != nil {
		t.Fatal(err)
	}
	return api, ops
}

func noop(context.Context, *struct{}) (*emptyOutput, error) { return &emptyOutput{}, nil }

func get(id, path string) huma.Operation {
	return huma.Operation{OperationID: id, Method: http.MethodGet, Path: path}
}

func TestAddEnforcesRules(t *testing.T) {
	t.Parallel()
	api, ops := newOps(t)
	humakit.Add(ops, get("public", "/public"), humakit.Public(), noop)
	humakit.Add(ops, get("me", "/me"), humakit.SignedIn(), noop)
	humakit.Add(ops, get("admin", "/admin"), humakit.Can(perm("item:write")), noop)

	cases := []struct {
		name, path, perm string
		status           int
	}{
		{"public anonymous", "/public", "", 204},
		{"signed in anonymous", "/me", "", 401},
		{"signed in", "/me", "x", 204},
		{"permission missing", "/admin", "x", 403},
		{"permission held", "/admin", "item:write", 204},
		{"unclassified error fails closed", "/admin", "broken", 500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := api.Get(tc.path, "X-Perm: "+tc.perm)
			if resp.Code != tc.status {
				t.Fatalf("status = %d: %s", resp.Code, resp.Body)
			}
			if strings.Contains(resp.Body.String(), "secret") {
				t.Errorf("body leaks the cause: %s", resp.Body)
			}
		})
	}
}

func TestRefusedCallerReachesNeitherParsingNorHandler(t *testing.T) {
	t.Parallel()
	api, ops := newOps(t)
	var (
		mu    sync.Mutex
		calls []string
	)
	add := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, s)
	}
	op := huma.Operation{OperationID: "create", Method: http.MethodPost, Path: "/items"}
	op.Middlewares = huma.Middlewares{func(ctx huma.Context, next func(huma.Context)) {
		add("middleware")
		next(ctx)
	}}
	humakit.Add(ops, op, humakit.Can(perm("item:write")),
		func(context.Context, *itemInput) (*emptyOutput, error) {
			add("handler")
			return &emptyOutput{}, nil
		})

	for _, body := range []string{`{"name":"x"}`, `not json`} {
		if resp := api.Post("/items", "X-Perm: other", strings.NewReader(body)); resp.Code != 403 {
			t.Errorf("%s: status = %d: %s", body, resp.Code, resp.Body)
		}
	}
	if len(calls) != 0 {
		t.Errorf("refused request ran %v", calls)
	}
	if resp := api.Post("/items", "X-Perm: item:write", strings.NewReader(`{"name":"x"}`)); resp.Code != 422 {
		t.Errorf("allowed invalid request = %d: %s", resp.Code, resp.Body)
	}
}

func TestAddPanics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		op   huma.Operation
		rule humakit.Rule
		want string
	}{
		{"zero rule", get("a", "/a"), humakit.Rule{}, "has no rule"},
		{"zero rule with MCP", get("a", "/a"), humakit.Rule{}.MCP("read", ""), "has no rule"},
		{"nil permission", get("a", "/a"), humakit.Can(nil), "has no rule"},
		{"empty permission", get("a", "/a"), humakit.Can(perm("")), "has no rule"},
		{"empty class", get("a", "/a"), humakit.Public().MCP("", ""), "unknown MCP class"},
		{"unknown class", get("a", "/a"), humakit.Public().MCP("maybe", ""), "unknown MCP class"},
		{"empty ID", get("", "/a"), humakit.Public(), "no operation ID"},
		{"duplicate ID", get("first", "/a"), humakit.Public(), "duplicate operation ID"},
		{"duplicate after space replacement", get("the first", "/a"), humakit.Public(), "duplicate operation ID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, ops := newOps(t)
			humakit.Add(ops, get("first", "/first"), humakit.Public(), noop)
			humakit.Add(ops, get("the-first", "/the-first"), humakit.Public(), noop)
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, tc.want) {
					t.Errorf("panic = %q, want %q", msg, tc.want)
				}
			}()
			humakit.Add(ops, tc.op, tc.rule, noop)
		})
	}
}

func TestNewOperationsInvalid(t *testing.T) {
	t.Parallel()
	_, api := humatest.New(t)
	if _, err := humakit.NewOperations(nil, authorize); !errors.Is(err, humakit.ErrInvalidOption) {
		t.Errorf("nil api: %v", err)
	}
	if _, err := humakit.NewOperations(api, nil); !errors.Is(err, humakit.ErrInvalidOption) {
		t.Errorf("nil authorizer: %v", err)
	}
}

func TestListMatchesDocument(t *testing.T) {
	t.Parallel()
	api, ops := newOps(t)
	shared := map[string]any{"x-other": "kept", "x-mcp-class": "destructive", "x-mcp-permission": "stale"}
	list := get("list-items", "/items")
	list.Summary, list.Extensions = "List items", shared
	humakit.Add(ops, list, humakit.Can(perm("item:read")).MCP("read", ""), noop)
	create := huma.Operation{OperationID: "create item", Method: http.MethodPost, Path: "/items", Extensions: shared}
	humakit.Add(ops, create, humakit.Can(perm("item:write")).MCP("write", "add_item"), noop)
	humakit.Add(ops, get("me", "/me"), humakit.SignedIn(), noop)
	hidden := get("health", "/health")
	hidden.Hidden = true
	humakit.Add(ops, hidden, humakit.Public(), noop)

	want := []humakit.OperationInfo{
		{ID: "create-item", Method: "POST", Path: "/items", Permission: "item:write", MCPClass: "write", MCPTool: "add_item"},
		{ID: "health", Method: "GET", Path: "/health", Public: true},
		{ID: "list-items", Method: "GET", Path: "/items", Summary: "List items", Permission: "item:read", MCPClass: "read", MCPTool: "list-items"},
		{ID: "me", Method: "GET", Path: "/me"},
	}
	got := ops.List()
	if !slices.Equal(got, want) {
		t.Fatalf("List = %+v\nwant %+v", got, want)
	}
	got[0].ID = "changed"
	if ops.List()[0].ID != "create-item" {
		t.Error("List returned shared memory")
	}
	if len(shared) != 3 || shared["x-mcp-permission"] != "stale" {
		t.Errorf("caller's extensions changed: %v", shared)
	}
	if err := ops.Check(); err != nil {
		t.Errorf("Check = %v", err)
	}

	// The extensions as a reader of the published document sees them.
	var doc struct {
		Paths map[string]map[string]map[string]any
	}
	if err := json.Unmarshal(api.Get("/openapi.json").Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	extensions := func(method, path string) map[string]any {
		out := maps.Clone(doc.Paths[path][method])
		maps.DeleteFunc(out, func(k string, _ any) bool { return !strings.HasPrefix(k, "x-") })
		return out
	}
	for _, tc := range []struct {
		method, path string
		want         map[string]any
	}{
		{"get", "/items", map[string]any{"x-other": "kept", "x-mcp-permission": "item:read", "x-mcp-class": "read", "x-mcp-tool": "list-items"}},
		{"post", "/items", map[string]any{"x-other": "kept", "x-mcp-permission": "item:write", "x-mcp-class": "write", "x-mcp-tool": "add_item"}},
		{"get", "/me", map[string]any{}},
	} {
		if got := extensions(tc.method, tc.path); !maps.Equal(got, tc.want) {
			t.Errorf("%s %s: extensions = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestPermissionWithoutMCP(t *testing.T) {
	t.Parallel()
	api, ops := newOps(t)
	humakit.Add(ops, get("a", "/a"), humakit.Can(perm("item:read")), noop)
	want := map[string]any{"x-mcp-permission": "item:read"}
	if got := api.OpenAPI().Paths["/a"].Get.Extensions; !maps.Equal(got, want) {
		t.Errorf("extensions = %v, want %v", got, want)
	}
}

func TestCheckReportsDirectRegistration(t *testing.T) {
	t.Parallel()
	api, ops := newOps(t)
	humakit.Add(ops, get("a", "/a"), humakit.Public(), noop)
	humakit.Add(ops, get("b", "/b"), humakit.Public(), noop)
	huma.Register(api, get("direct", "/direct"), noop)
	// A direct registration on a path of the registry is found too.
	huma.Register(api, huma.Operation{OperationID: "over", Method: http.MethodPut, Path: "/b"}, noop)

	err := ops.Check()
	if !errors.Is(err, humakit.ErrUnregistered) {
		t.Fatalf("Check = %v", err)
	}
	if want := "GET /direct (direct), PUT /b (over)"; !strings.HasSuffix(err.Error(), want) {
		t.Errorf("Check = %v, want suffix %q", err, want)
	}
}

func TestOperationsOnGroup(t *testing.T) {
	t.Parallel()
	api, _ := newOps(t)
	group := huma.NewGroup(api, "/v1")
	ops, err := humakit.NewOperations(group, authorize)
	if err != nil {
		t.Fatal(err)
	}
	humakit.Add(ops, get("a", "/a"), humakit.SignedIn(), noop)

	want := []humakit.OperationInfo{{ID: "a", Method: "GET", Path: "/v1/a"}}
	if got := ops.List(); !slices.Equal(got, want) {
		t.Errorf("List = %+v", got)
	}
	if err := ops.Check(); err != nil {
		t.Errorf("Check = %v", err)
	}
	if resp := api.Get("/v1/a"); resp.Code != 401 {
		t.Errorf("status = %d", resp.Code)
	}
}

func TestOperationsConcurrentReads(t *testing.T) {
	t.Parallel()
	_, ops := newOps(t)
	humakit.Add(ops, get("b", "/b"), humakit.Public(), noop)
	humakit.Add(ops, get("a", "/a"), humakit.Public(), noop)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if list := ops.List(); len(list) != 2 || list[0].ID != "a" {
				t.Errorf("List = %+v", list)
			}
			if err := ops.Check(); err != nil {
				t.Errorf("Check = %v", err)
			}
		})
	}
	wg.Wait()
}

// Not parallel: it changes the configuration every other test relies on.
func TestInstallConcurrently(t *testing.T) { //nolint:paralleltest // changes process-wide configuration
	defer humakit.Install()
	pw := &apperr.ProblemWriter{TypeBase: "https://example.com/problems/"}
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() { humakit.Install(humakit.WithProblemWriter(pw)) })
	}
	wg.Wait()
	p, ok := huma.NewError(http.StatusNotFound, "gone").(*humakit.ProblemError)
	if !ok || !strings.HasPrefix(p.Type, pw.TypeBase) {
		t.Errorf("NewError = %#v", p)
	}
	humakit.Install()
	if p, ok := huma.NewError(http.StatusNotFound, "gone").(*humakit.ProblemError); !ok || p.Type != "about:blank" {
		t.Errorf("last call did not win: %#v", p)
	}
}
