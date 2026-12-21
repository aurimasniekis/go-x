package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

// newTodoAPI is a tiny application API: GET /api/todos/{id}, guarded by a
// bearer token as any real API would be.
func newTodoAPI() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/todos/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"title":"Unauthorized","status":401,"detail":"a valid token is required"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": r.PathValue("id"), "title": "Water the plants", "done": false})
	})
	return mux
}

// printResult prints a tool result as the model sees it.
func printResult(res *mcp.CallToolResult) {
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			fmt.Printf("isError=%v %s\n", res.IsError, strings.TrimSpace(t.Text))
		}
	}
}

// listAndCall connects an in-memory client to server, lists its tools and
// calls get_todo twice: once well, once without its argument.
func listAndCall(ctx context.Context, server *mcp.Server) error {
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverT, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		return err
	}
	defer func() { _ = cs.Close() }()

	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		return err
	}
	fmt.Println(list.Tools[0].Name+":", list.Tools[0].Description)

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_todo", Arguments: map[string]any{"id": "7"}})
	if err != nil {
		return err
	}
	printResult(res)

	// Arguments are checked against the schema before the API is called.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_todo", Arguments: map[string]any{}})
	if err != nil {
		return err
	}
	fmt.Println("isError:", res.IsError)
	return nil
}

// Example offers one operation of an existing API as an MCP tool, from a
// hand-written registry, and calls it through an in-memory client. The
// call runs through the API's own handler, so its token check applies:
// the tool can never do what the HTTP API would refuse.
func Example() {
	tools := []mcpserver.Tool{{
		Name:        "get_todo",
		Title:       "Get a to-do",
		Description: "Read one to-do by ID.",
		Class:       mcpserver.ClassRead,
		Method:      http.MethodGet,
		Path:        "/todos/{id}",
		Params:      []mcpserver.Param{{Name: "id", In: mcpserver.InPath}},
		Permission:  "todos:read",
	}}
	// The input schema is derived: {"id": string}, required.
	srv, err := mcpserver.New(&mcp.Implementation{Name: "todos", Version: "v1"}, tools,
		mcpserver.InProcess(newTodoAPI(), mcpserver.WithPathPrefix("/api")),
		// Over HTTP, the caller's Authorization header is forwarded by
		// default; an in-memory client has none, so give one here.
		mcpserver.WithCredentials(func(context.Context, *mcp.CallToolRequest) http.Header {
			return http.Header{"Authorization": {"Bearer s3cret"}}
		}),
	)
	if err != nil {
		log.Fatal(err)
	}

	ctx := context.Background()
	if err := listAndCall(ctx, srv.MCP()); err != nil {
		log.Fatal(err)
	}
	// Output:
	// get_todo: [read-only] Read one to-do by ID. Requires the todos:read permission.
	// isError=false {"done":false,"id":"7","title":"Water the plants"}
	// isError: true
}

// FromOpenAPI turns the operations marked with x-mcp-class into tools. The
// tool name comes from x-mcp-tool or the operationId, the arguments from
// the parameters and the request body, with $refs copied into $defs.
func ExampleFromOpenAPI() {
	doc := []byte(`{
  "openapi": "3.1.0",
  "paths": {
    "/todos": {
      "get":  {"operationId": "listTodos", "summary": "List to-dos", "x-mcp-class": "read",
               "parameters": [{"name": "done", "in": "query", "schema": {"type": "boolean"}}]},
      "post": {"operationId": "createTodo", "summary": "Create a to-do", "x-mcp-class": "write",
               "x-mcp-permission": "todos:write",
               "requestBody": {"required": true, "content": {"application/json":
                 {"schema": {"$ref": "#/components/schemas/NewTodo"}}}}}
    },
    "/todos/{id}": {
      "delete": {"operationId": "deleteTodo", "x-mcp-class": "destructive", "x-mcp-tool": "remove_todo",
                 "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}]}
    },
    "/admin/backup": {"post": {"operationId": "backup"}}
  },
  "components": {"schemas": {"NewTodo": {"type": "object", "required": ["title"],
    "properties": {"title": {"type": "string"}}}}}
}`)
	tools, err := mcpserver.FromOpenAPI(doc)
	if err != nil {
		log.Fatal(err)
	}
	for i := range tools {
		t := &tools[i]
		schema, _ := json.Marshal(t.InputSchema)
		fmt.Printf("%s (%s %s, %s): %s\n", t.Name, t.Method, t.Path, t.Class, schema)
	}
	// Output:
	// create_todo (POST /todos, write): {"type":"object","properties":{"body":{"$ref":"#/$defs/NewTodo"}},"$defs":{"NewTodo":{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}},"required":["body"],"additionalProperties":false}
	// list_todos (GET /todos, read): {"type":"object","properties":{"done":{"type":"boolean"}},"additionalProperties":false}
	// remove_todo (DELETE /todos/{id}, destructive): {"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}
}

// WithFlatBodies offers the properties of an object request body as
// top-level arguments, so a model calls {"title":"Buy milk"} and not
// {"body":{"title":"Buy milk"}}.
func ExampleWithFlatBodies() {
	doc := []byte(`{
  "openapi": "3.1.0",
  "paths": {
    "/todos": {
      "post": {"operationId": "createTodo", "x-mcp-class": "write",
               "requestBody": {"required": true, "content": {"application/json":
                 {"schema": {"$ref": "#/components/schemas/NewTodo"}}}}}
    }
  },
  "components": {"schemas": {"NewTodo": {"type": "object", "required": ["title"],
    "properties": {"title": {"type": "string"}, "done": {"type": "boolean"}}}}}
}`)
	tools, err := mcpserver.FromOpenAPI(doc, mcpserver.WithFlatBodies())
	if err != nil {
		log.Fatal(err)
	}
	schema, _ := json.Marshal(tools[0].InputSchema)
	fmt.Println(tools[0].FlatBody, string(schema))
	// Output:
	// true {"type":"object","properties":{"done":{"type":"boolean"},"title":{"type":"string"}},"required":["title"],"additionalProperties":false}
}

// Handler serves the tools over streamable HTTP, next to the API. The
// caller's bearer token is checked first and then forwarded to the API
// with every call; batches and cross-origin browser requests are refused.
func ExampleServer_Handler() {
	api := newTodoAPI()
	tools := []mcpserver.Tool{{
		Name: "get_todo", Class: mcpserver.ClassRead, Method: http.MethodGet, Path: "/todos/{id}",
		Params: []mcpserver.Param{{Name: "id", In: mcpserver.InPath}},
	}}
	srv, err := mcpserver.New(nil, tools, mcpserver.InProcess(api, mcpserver.WithPathPrefix("/api")))
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.Handle("/mcp", srv.Handler(mcpserver.HandlerOptions{
		// The application's own check; here, that a bearer token is present.
		Authenticate:     func(r *http.Request) bool { return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") },
		ResourceMetadata: "https://todo.example.com/.well-known/oauth-protected-resource",
	}))

	send := func(auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "https://todo.example.com/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_todo","arguments":{"id":"7"}}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	w := send("")
	fmt.Println(w.Code, w.Header().Get("WWW-Authenticate"))

	w = send("Bearer s3cret")
	var resp struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	fmt.Println(w.Code, resp.Result.StructuredContent["title"])
	// Output:
	// 401 Bearer realm="mcp", resource_metadata="https://todo.example.com/.well-known/oauth-protected-resource"
	// 200 Water the plants
}

// Remote sends each call to a running API over HTTP, as a stdio server
// beside the application does: there are no HTTP headers on stdio, so the
// credentials are one token. The server would then run with
// srv.ServeStdio(ctx); here the API is a fake http.RoundTripper and the
// client an in-memory one.
func ExampleRemote() {
	api := newTodoAPI()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r) // stands in for https://todo.example.com
		return w.Result(), nil
	})}
	tools := []mcpserver.Tool{{
		Name: "get_todo", Class: mcpserver.ClassRead, Method: http.MethodGet, Path: "/todos/{id}",
		Params: []mcpserver.Param{{Name: "id", In: mcpserver.InPath}},
	}}
	auth := http.Header{"Authorization": {"Bearer s3cret"}} // in a real server: os.Getenv("TODO_TOKEN")
	srv, err := mcpserver.New(&mcp.Implementation{Name: "todos", Version: "v1"}, tools,
		mcpserver.Remote("https://todo.example.com/api", client),
		mcpserver.WithCredentials(func(context.Context, *mcp.CallToolRequest) http.Header { return auth }))
	if err != nil {
		log.Fatal(err)
	}
	if err := listAndCall(context.Background(), srv.MCP()); err != nil {
		log.Fatal(err)
	}
	// Output:
	// get_todo: [read-only]
	// isError=false {"done":false,"id":"7","title":"Water the plants"}
	// isError: true
}

type greetIn struct {
	Name string `json:"name" jsonschema:"who to greet"`
}

// NewHandler and ObserveCalls give servers with typed SDK tools, which do
// not go through an HTTP API, the same hardened endpoint and the same
// call observation (audit, metrics) as a Server.
func ExampleNewHandler() {
	srv := mcp.NewServer(&mcp.Implementation{Name: "greeter"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "greet", Description: "Greet someone"},
		func(_ context.Context, _ *mcp.CallToolRequest, in greetIn) (*mcp.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"greeting": "Hello, " + in.Name}, nil
		})
	srv.AddReceivingMiddleware(mcpserver.ObserveCalls(func(_ context.Context, c mcpserver.CallInfo) {
		fmt.Println("observed:", c.Tool, c.Outcome)
	}, nil))
	h := mcpserver.NewHandler(srv, mcpserver.HandlerOptions{AllowUnauthenticated: true}) // behind the app's own auth

	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "https://greeter.example.com/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"greet","arguments":{"name":"Ada"}}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	fmt.Println(w.Code, strings.Contains(w.Body.String(), "Hello, Ada"))

	// A JSON-RPC batch is refused before the SDK sees it.
	r = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "https://greeter.example.com/mcp", strings.NewReader(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`))
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	fmt.Println(w.Code, w.Header().Get("Content-Type"))
	// Output:
	// observed: greet ok
	// 200 true
	// 400 application/problem+json
}

// Markdown renders the tool reference to keep in the application's docs;
// a test that compares it with the committed copy keeps them in sync.
func ExampleServer_Markdown() {
	tools := []mcpserver.Tool{
		{
			Name: "get_todo", Description: "Read one to-do.", Class: mcpserver.ClassRead, Method: http.MethodGet,
			Path: "/todos/{id}", Params: []mcpserver.Param{{Name: "id", In: mcpserver.InPath}}, Permission: "todos:read",
		},
		{
			Name: "delete_todo", Description: "Delete a to-do.", Class: mcpserver.ClassDestructive, Method: http.MethodDelete,
			Path: "/todos/{id}", Params: []mcpserver.Param{{Name: "id", In: mcpserver.InPath}}, Permission: "todos:delete",
		},
	}
	srv, err := mcpserver.New(nil, tools, mcpserver.InProcess(newTodoAPI()))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(srv.Markdown())
	// Output:
	// | Tool | Class | Operation | Permission | Description |
	// | ---- | ----- | --------- | ---------- | ----------- |
	// | `delete_todo` | **destructive** | `DELETE /todos/{id}` | `todos:delete` | Delete a to-do. |
	// | `get_todo` | read | `GET /todos/{id}` | `todos:read` | Read one to-do. |
}

// ErrorResult builds the same tool error the server returns, for
// WithErrorMapper or tools of your own.
func ExampleErrorResult() {
	res := mcpserver.ErrorResult("quota_exceeded", "the monthly quota is used up", map[string]any{"resets": "2026-02-01"})
	b, _ := json.Marshal(res.StructuredContent)
	fmt.Println(res.IsError, string(b))
	// Output:
	// true {"error":{"code":"quota_exceeded","message":"the monthly quota is used up","resets":"2026-02-01"}}
}

type roleKey struct{}

// WithToolFilter offers each caller the tools its context allows: put the
// principal in the request context with middleware in front of
// [Server.Handler], read it in the filter. A rejected tool is neither
// listed nor callable. Here ToolsFor shows what each role is offered.
func ExampleWithToolFilter() {
	tools := []mcpserver.Tool{
		{Name: "get_todo", Class: mcpserver.ClassRead, Method: http.MethodGet, Path: "/todos/{id}", Params: []mcpserver.Param{{Name: "id", In: mcpserver.InPath}}},
		{Name: "get_token", Class: mcpserver.ClassSensitiveRead, Method: http.MethodGet, Path: "/token"},
		{Name: "drop_todos", Class: mcpserver.ClassDestructive, Method: http.MethodDelete, Path: "/todos"},
		{Name: "debug_dump", Class: mcpserver.ClassExcluded, Method: http.MethodGet, Path: "/debug"},
	}
	byRole := map[string]mcpserver.ToolFilter{
		"viewer": mcpserver.AllowClasses(mcpserver.ClassRead),
		"admin":  mcpserver.AllowClasses(mcpserver.ClassRead, mcpserver.ClassSensitiveRead, mcpserver.ClassDestructive),
	}
	srv, err := mcpserver.New(nil, tools, mcpserver.InProcess(newTodoAPI()),
		mcpserver.WithToolFilter(func(ctx context.Context, t mcpserver.Tool) bool {
			role, _ := ctx.Value(roleKey{}).(string)
			f := byRole[role]
			return f != nil && f(ctx, t)
		}))
	if err != nil {
		log.Fatal(err)
	}
	for _, role := range []string{"viewer", "admin", "stranger"} {
		ctx := context.WithValue(context.Background(), roleKey{}, role)
		var names []string
		for _, t := range srv.ToolsFor(ctx) { //nolint:gocritic // rangeValCopy: an example, clarity first
			names = append(names, t.Name)
		}
		fmt.Printf("%s: %v\n", role, names)
	}
	// Output:
	// viewer: [get_todo]
	// admin: [drop_todos get_todo get_token]
	// stranger: []
}

// WithApprover decides, per call, whether a tool marked ApprovalRequired
// may run. A held call does not reach the API; the model is told how to
// get approval and can call again.
func ExampleWithApprover() {
	tools := []mcpserver.Tool{{
		Name: "drop_todos", Class: mcpserver.ClassDestructive, Method: http.MethodDelete, Path: "/todos",
		ApprovalRequired: true,
	}}
	srv, err := mcpserver.New(nil, tools, mcpserver.InProcess(http.NotFoundHandler()),
		mcpserver.WithApprover(func(_ context.Context, r mcpserver.ApprovalRequest) mcpserver.Approval {
			// The zero Approval allows the call; this one holds it.
			return mcpserver.Approval{
				Verdict: mcpserver.ApprovalHold,
				Message: "a person must approve " + r.Tool.Name,
				Details: map[string]any{"request_id": "req-1"},
			}
		}))
	if err != nil {
		log.Fatal(err)
	}
	res, err := callOnce(context.Background(), srv.MCP(), "drop_todos")
	if err != nil {
		log.Fatal(err)
	}
	printResult(res)
	// Output:
	// isError=true {"error":{"code":"approval_required","message":"a person must approve drop_todos","request_id":"req-1"}}
}

// MinProtocolVersion refuses clients that send an older Mcp-Protocol-Version
// header, before any MCP processing.
func ExampleHandlerOptions() {
	srv, err := mcpserver.New(nil, nil, mcpserver.InProcess(http.NotFoundHandler()))
	if err != nil {
		log.Fatal(err)
	}
	h := srv.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true, MinProtocolVersion: "2025-06-18"})
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "https://app.example.com/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Mcp-Protocol-Version", "2025-03-26")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	fmt.Println(w.Code, strings.Contains(w.Body.String(), "protocol version 2025-06-18 or later"))
	// Output: 400 true
}

// callOnce connects an in-memory client to server and calls one tool
// without arguments.
func callOnce(ctx context.Context, server *mcp.Server, tool string) (*mcp.CallToolResult, error) {
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverT, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cs.Close() }()
	return cs.CallTool(ctx, &mcp.CallToolParams{Name: tool})
}
