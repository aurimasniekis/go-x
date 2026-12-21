package mcpserver_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

// recorder is a Dispatcher that keeps the last request.
type recorder struct {
	mu   sync.Mutex
	last mcpserver.Request
}

func (d *recorder) Do(_ context.Context, r mcpserver.Request) (mcpserver.Response, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last = r
	return mcpserver.Response{Status: http.StatusOK, Body: []byte(`{}`)}, nil
}

func (d *recorder) header(name string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last.Header.Values(name)
}

const ifMatchDoc = `{
  "openapi": "3.1.0",
  "paths": {
    "/n/{id}": {
      "get": {"operationId": "getN", "x-mcp-class": "read", "parameters": [
        {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}},
        {"name": "If-Match", "in": "header", "required": true, "schema": {"type": "string"}}]},
      "put": {"operationId": "putN", "x-mcp-class": "write", "parameters": [
        {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}},
        {"name": "If-Match", "in": "header", "required": true, "schema": {"type": "string"}}]},
      "delete": {"operationId": "deleteN", "x-mcp-class": "destructive", "parameters": [
        {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}},
        {"name": "if-match", "in": "header", "schema": {"type": "string"}}]},
      "patch": {"operationId": "patchN", "x-mcp-class": "write", "parameters": [
        {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}]}
    }
  }
}`

func TestWithDefaultIfMatch(t *testing.T) {
	t.Parallel()
	tools, err := mcpserver.FromOpenAPI([]byte(ifMatchDoc))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		tool    string
		args    map[string]any
		want    []string
		isError bool
	}{
		{name: "write, left out", tool: "put_n", args: map[string]any{"id": "1"}, want: []string{"*"}},
		{name: "destructive, left out", tool: "delete_n", args: map[string]any{"id": "1"}, want: []string{"*"}},
		{name: "given", tool: "put_n", args: map[string]any{"id": "1", "if_match": `"v3"`}, want: []string{`"v3"`}},
		{name: "empty", tool: "delete_n", args: map[string]any{"id": "1", "if_match": ""}, want: []string{"*"}},
		{name: "no parameter", tool: "patch_n", args: map[string]any{"id": "1"}},
		{name: "read stays required", tool: "get_n", args: map[string]any{"id": "1"}, isError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &recorder{}
			srv, err := mcpserver.New(nil, tools, d, mcpserver.WithDefaultIfMatch("*"))
			if err != nil {
				t.Fatal(err)
			}
			cs := connect(t, srv.MCP())
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tt.tool, Arguments: tt.args})
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError != tt.isError {
				t.Fatalf("IsError = %v, want %v", res.IsError, tt.isError)
			}
			if tt.isError {
				return
			}
			if got := d.header("If-Match"); !slices.Equal(got, tt.want) {
				t.Errorf("If-Match = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWithDefaultIfMatchSchema(t *testing.T) {
	t.Parallel()
	tools, err := mcpserver.FromOpenAPI([]byte(ifMatchDoc))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := mcpserver.New(nil, tools, &recorder{}, mcpserver.WithDefaultIfMatch("*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range srv.Tools() {
		prop := tool.InputSchema.Properties["if_match"]
		switch tool.Name {
		case "put_n":
			if slices.Contains(tool.InputSchema.Required, "if_match") || string(prop.Default) != `"*"` {
				t.Errorf("%s: required %v, default %s", tool.Name, tool.InputSchema.Required, prop.Default)
			}
		case "get_n":
			if !slices.Contains(tool.InputSchema.Required, "if_match") || prop.Default != nil {
				t.Errorf("%s: required %v, default %s", tool.Name, tool.InputSchema.Required, prop.Default)
			}
		}
	}
	// The caller's tools are not changed.
	for _, tool := range tools {
		if tool.Name == "put_n" && (!slices.Equal(tool.InputSchema.Required, []string{"id", "if_match"}) ||
			tool.InputSchema.Properties["if_match"].Default != nil) {
			t.Errorf("caller's schema changed: %v", tool.InputSchema.Required)
		}
	}
}

func TestWithDefaultIfMatchOption(t *testing.T) {
	t.Parallel()
	if _, err := mcpserver.New(nil, nil, &recorder{}, mcpserver.WithDefaultIfMatch("*\r\nX: y")); !errors.Is(err, mcpserver.ErrInvalidOption) {
		t.Errorf("control characters: err = %v", err)
	}
	if _, err := mcpserver.New(nil, nil, &recorder{}, mcpserver.WithDefaultIfMatch("")); err != nil {
		t.Errorf("empty: err = %v", err)
	}
}

func TestWithPermissionExtension(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"openapi":"3.1.0","paths":{"/n":{"get":{"operationId":"listN","x-mcp-class":"read",
		"x-mcp-permission":"old:read","x-required-permission":"n:read"}}}}`)
	tests := []struct {
		name    string
		ext     string
		want    string
		wantErr error
	}{
		{name: "default", want: "old:read"},
		{name: "renamed", ext: "x-required-permission", want: "n:read"},
		{name: "absent", ext: "x-other", want: ""},
		{name: "not an extension", ext: "permission", wantErr: mcpserver.ErrInvalidOption},
		{name: "the class", ext: mcpserver.ExtClass, wantErr: mcpserver.ErrInvalidOption},
		{name: "the tool name", ext: mcpserver.ExtTool, wantErr: mcpserver.ErrInvalidOption},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tools, err := mcpserver.FromOpenAPI(doc, mcpserver.WithPermissionExtension(tt.ext))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err == nil && tools[0].Permission != tt.want {
				t.Errorf("Permission = %q, want %q", tools[0].Permission, tt.want)
			}
		})
	}
	bad := []byte(`{"openapi":"3.1.0","paths":{"/n":{"get":{"operationId":"listN","x-mcp-class":"read","x-p":1}}}}`)
	if _, err := mcpserver.FromOpenAPI(bad, mcpserver.WithPermissionExtension("x-p")); !errors.Is(err, mcpserver.ErrInvalidDocument) {
		t.Errorf("wrong type: err = %v", err)
	}
}

type callerKey struct{}

type markKey struct{}

// TestInProcessRequestContext pins what an application relies on to tell an
// MCP call apart: context values set around the /mcp endpoint, and by a
// wrapper of the dispatched handler, reach the API handler over streamable
// HTTP, together with the caller's credentials.
func TestInProcessRequestContext(t *testing.T) {
	t.Parallel()
	type seen struct{ principal, channel, authorization, client string }
	got := make(chan seen, 1)
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := r.Context().Value(callerKey{}).(string)
		channel, _ := r.Context().Value(markKey{}).(string)
		got <- seen{principal, channel, r.Header.Get("Authorization"), r.Header.Get("X-Mcp-Client")}
		writeJSON(w, http.StatusOK, map[string]any{})
	})
	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), markKey{}, "mcp")))
	})
	tools := []mcpserver.Tool{{Name: "ping", Class: mcpserver.ClassRead, Method: http.MethodGet, Path: "/ping"}}
	srv, err := mcpserver.New(nil, tools, mcpserver.InProcess(marked),
		mcpserver.WithCredentials(func(_ context.Context, req *mcp.CallToolRequest) http.Header {
			h := http.Header{"Authorization": req.Extra.Header.Values("Authorization")}
			if c := req.ClientInfo(); c != nil {
				h.Set("X-Mcp-Client", c.Name)
			}
			return h
		}))
	if err != nil {
		t.Fatal(err)
	}
	mcpHandler := srv.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mcpHandler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, "app-1")))
	}))
	t.Cleanup(ts.Close)

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent-x"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:             ts.URL,
		HTTPClient:           &http.Client{Transport: bearer{"Bearer t0k"}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "ping"})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: %v, %+v", err, res)
	}
	s := <-got
	want := seen{principal: "app-1", channel: "mcp", authorization: "Bearer t0k", client: "agent-x"}
	if s != want {
		t.Errorf("handler saw %+v, want %+v", s, want)
	}
}

// bearer adds an Authorization header to every request.
type bearer struct{ value string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", b.value)
	return http.DefaultTransport.RoundTrip(r)
}
