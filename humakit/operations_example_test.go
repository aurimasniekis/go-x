package humakit_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

// permission is any fmt.Stringer, such as an rbac.Permission.
type permission string

func (p permission) String() string { return string(p) }

func exampleAPI() huma.API {
	return humago.New(http.NewServeMux(), huma.DefaultConfig("demo", "1.0.0"))
}

// nobody is an authorizer for callers that are not signed in.
func nobody(context.Context, string) error {
	return apperr.New(apperr.CodeUnauthenticated, "sign in")
}

func ping(context.Context, *struct{}) (*struct{}, error) { return &struct{}{}, nil }

// Add registers an operation with its rule. The authorizer sees the
// permission of the rule, "" for signed in only, and is not asked for public
// operations.
func ExampleAdd() {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("demo", "1.0.0"))
	ops, err := humakit.NewOperations(api, func(_ context.Context, perm string) error {
		fmt.Printf("authorize %q\n", perm)
		return apperr.New(apperr.CodeForbidden, "not allowed")
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	humakit.Add(ops, huma.Operation{OperationID: "health", Method: http.MethodGet, Path: "/health"},
		humakit.Public(), ping)
	humakit.Add(ops, huma.Operation{OperationID: "me", Method: http.MethodGet, Path: "/me"},
		humakit.SignedIn(), ping)
	humakit.Add(ops, huma.Operation{OperationID: "list-users", Method: http.MethodGet, Path: "/users"},
		humakit.Can(permission("user:read")), ping)

	for _, path := range []string{"/health", "/me", "/users"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		fmt.Println(path, w.Code)
	}
	// Output:
	// /health 204
	// authorize ""
	// /me 403
	// authorize "user:read"
	// /users 403
}

// NewOperations needs the API and the function that authorizes callers.
func ExampleNewOperations() {
	_, err := humakit.NewOperations(exampleAPI(), nil)
	fmt.Println(err)
	// Output: humakit: invalid option: authorizer must not be nil
}

// MCP also makes an operation an MCP tool. The tool name defaults to the
// operation ID, and the rule reaches the OpenAPI document, where
// mcpserver.FromOpenAPI reads it.
func ExampleRule_MCP() {
	api := exampleAPI()
	ops, _ := humakit.NewOperations(api, nobody)
	humakit.Add(ops, huma.Operation{OperationID: "delete-user", Method: http.MethodDelete, Path: "/users"},
		humakit.Can(permission("user:delete")).MCP("destructive", ""), ping)

	ext := api.OpenAPI().Paths["/users"].Delete.Extensions
	fmt.Println(ext["x-mcp-permission"], ext["x-mcp-class"], ext["x-mcp-tool"])
	// Output: user:delete destructive delete-user
}

// List describes the registered operations, sorted by ID.
func ExampleOperations_List() {
	ops, _ := humakit.NewOperations(exampleAPI(), nobody)
	humakit.Add(ops, huma.Operation{OperationID: "me", Method: http.MethodGet, Path: "/me"},
		humakit.SignedIn(), ping)
	humakit.Add(ops, huma.Operation{OperationID: "health", Method: http.MethodGet, Path: "/health"},
		humakit.Public(), ping)

	for _, o := range ops.List() {
		fmt.Println(o.ID, o.Method, o.Path, o.Public)
	}
	// Output:
	// health GET /health true
	// me GET /me false
}

// Check finds operations that bypassed the registry. Fail start-up, or a
// test, on its error.
func ExampleOperations_Check() {
	api := exampleAPI()
	ops, _ := humakit.NewOperations(api, nobody)
	huma.Register(api, huma.Operation{OperationID: "forgotten", Method: http.MethodGet, Path: "/forgotten"}, ping)

	fmt.Println(ops.Check())
	// Output: humakit: operations registered without a rule: GET /forgotten (forgotten)
}
