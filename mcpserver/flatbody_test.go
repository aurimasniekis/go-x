package mcpserver_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

const flatDoc = `{
  "openapi": "3.1.0",
  "paths": {
    "/things": {
      "post": {"operationId": "createThing", "x-mcp-class": "write",
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Thing"}}}}}
    },
    "/things/{id}": {
      "put": {"operationId": "replaceThing", "x-mcp-class": "write",
        "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}],
        "requestBody": {"content": {"application/json": {"schema": {"type": "object", "properties": {"title": {"type": "string"}}}}}}},
      "patch": {"operationId": "patchThing", "x-mcp-class": "write",
        "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}],
        "requestBody": {"content": {"application/json": {"schema": {"type": "object", "properties": {"id": {"type": "string"}}}}}}}
    },
    "/lists": {
      "post": {"operationId": "createList", "x-mcp-class": "write",
        "requestBody": {"content": {"application/json": {"schema": {"type": "array", "items": {"type": "string"}}}}}}
    },
    "/free": {
      "post": {"operationId": "createFree", "x-mcp-class": "write",
        "requestBody": {"content": {"application/json": {"schema": {"type": "object", "properties": {"a": {"type": "string"}}, "additionalProperties": true}}}}}
    },
    "/either": {
      "post": {"operationId": "createEither", "x-mcp-class": "write",
        "requestBody": {"content": {"application/json": {"schema": {"oneOf": [{"type": "object"}, {"type": "string"}]}}}}}
    },
    "/bare": {
      "post": {"operationId": "createBare", "x-mcp-class": "write",
        "requestBody": {"content": {"application/json": {"schema": {"type": "object"}}}}}
    }
  },
  "components": {"schemas": {
    "Thing": {"type": "object", "description": "A thing.", "required": ["location"], "additionalProperties": false,
      "properties": {
        "location": {"type": "string", "description": "Where."},
        "units": {"type": "string", "enum": ["metric", "imperial"]},
        "extra": {"$ref": "#/components/schemas/Extra"}}},
    "Extra": {"type": "object", "properties": {"n": {"type": "integer"}}}
  }}
}`

// capture is an API that records every request.
type capture struct {
	mu   sync.Mutex
	reqs []captured
}

type captured struct {
	method, path, contentType string
	body                      []byte
}

func (c *capture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.reqs = append(c.reqs, captured{r.Method, r.URL.Path, r.Header.Get("Content-Type"), b})
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (c *capture) last(t *testing.T) captured {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reqs) == 0 {
		t.Fatal("the API got no request")
	}
	return c.reqs[len(c.reqs)-1]
}

func flatTools(t *testing.T, opts ...mcpserver.OpenAPIOption) map[string]mcpserver.Tool {
	t.Helper()
	tools, err := mcpserver.FromOpenAPI([]byte(flatDoc), opts...)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]mcpserver.Tool{}
	for i := range tools {
		out[tools[i].Name] = tools[i]
	}
	return out
}

func schemaJSON(t *testing.T, tl mcpserver.Tool) map[string]any {
	t.Helper()
	b, err := json.Marshal(tl.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestFlatBodiesSchema(t *testing.T) {
	t.Parallel()
	tools := flatTools(t, mcpserver.WithFlatBodies())

	create := tools["create_thing"]
	if !create.Body || !create.FlatBody {
		t.Fatalf("create_thing Body=%v FlatBody=%v, want both", create.Body, create.FlatBody)
	}
	got := schemaJSON(t, create)
	props, _ := got["properties"].(map[string]any)
	if _, has := props["body"]; has {
		t.Errorf("create_thing still has a body argument: %v", props)
	}
	if diff := cmp.Diff([]any{"location"}, got["required"]); diff != "" {
		t.Errorf("required (-want +got):\n%s", diff)
	}
	if got["additionalProperties"] != false {
		t.Errorf("additionalProperties = %v, want false", got["additionalProperties"])
	}
	if loc, _ := props["location"].(map[string]any); loc["description"] != "Where." {
		t.Errorf("location = %v, want its description kept", loc)
	}
	if ref, _ := props["extra"].(map[string]any); ref["$ref"] != "#/$defs/Extra" {
		t.Errorf("extra = %v, want a $ref into $defs", ref)
	}
	defs, _ := got["$defs"].(map[string]any)
	if _, ok := defs["Extra"]; !ok || len(defs) != 1 {
		t.Errorf("$defs = %v, want only Extra", defs)
	}

	// A path parameter stays a parameter next to the body properties; an
	// optional requestBody does not require its properties.
	put := tools["replace_thing"]
	if !put.FlatBody || len(put.Params) != 1 || put.Params[0].Name != "id" {
		t.Errorf("replace_thing = %+v", put)
	}
	if diff := cmp.Diff([]any{"id"}, schemaJSON(t, put)["required"]); diff != "" {
		t.Errorf("replace_thing required (-want +got):\n%s", diff)
	}
}

func TestFlatBodiesFallBack(t *testing.T) {
	t.Parallel()
	tools := flatTools(t, mcpserver.WithFlatBodies())
	for _, tt := range []struct{ tool, why string }{
		{"patch_thing", "a body property is named like the path parameter"},
		{"create_list", "the body is an array"},
		{"create_free", "the body allows other properties"},
		{"create_either", "the body is a oneOf"},
		{"create_bare", "the body has no properties"},
	} {
		tl := tools[tt.tool]
		props, _ := schemaJSON(t, tl)["properties"].(map[string]any)
		if tl.FlatBody || !tl.Body || props["body"] == nil {
			t.Errorf("%s: FlatBody=%v properties=%v, want the body argument: %s", tt.tool, tl.FlatBody, props, tt.why)
		}
	}
	// Without the option nothing is flattened.
	if flatTools(t)["create_thing"].FlatBody {
		t.Error("create_thing is flat without WithFlatBodies")
	}
}

func TestFlatBodiesCall(t *testing.T) {
	t.Parallel()
	const text = "line one\nline two\r\n<tab>\t & \"quoted\" é"
	for _, mode := range []string{"in process", "remote"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			api := &capture{}
			d := mcpserver.InProcess(api)
			if mode == "remote" {
				srv := httptest.NewServer(api)
				t.Cleanup(srv.Close)
				d = mcpserver.Remote(srv.URL, srv.Client())
			}
			var tools []mcpserver.Tool
			for _, tl := range flatTools(t, mcpserver.WithFlatBodies()) {
				tools = append(tools, tl)
			}
			s, err := mcpserver.New(nil, tools, d)
			if err != nil {
				t.Fatal(err)
			}
			cs := connect(t, s.MCP())

			res := call(t, cs, "create_thing", map[string]any{"location": text, "units": "metric", "extra": map[string]any{"n": 3}})
			if res.IsError {
				t.Fatalf("call: %s", textOf(res))
			}
			req := api.last(t)
			if req.method != "POST" || req.path != "/things" || req.contentType != "application/json" {
				t.Errorf("request = %+v", req)
			}
			var body struct {
				Location string         `json:"location"`
				Units    string         `json:"units"`
				Extra    map[string]any `json:"extra"`
			}
			if err := json.Unmarshal(req.body, &body); err != nil {
				t.Fatalf("body %q: %v", req.body, err)
			}
			if body.Location != text || body.Units != "metric" || body.Extra["n"] != float64(3) {
				t.Errorf("body = %q", req.body)
			}
			if want := `{"extra":{"n":3},"location":"line one\nline two\r\n<tab>\t & \"quoted\" é","units":"metric"}`; string(req.body) != want {
				t.Errorf("body = %s\nwant %s", req.body, want)
			}

			// A path argument is not part of the body; no body argument is "{}".
			if res := call(t, cs, "replace_thing", map[string]any{"id": "a b"}); res.IsError {
				t.Fatalf("replace_thing: %s", textOf(res))
			}
			if req := api.last(t); req.path != "/things/a b" || string(req.body) != "{}" {
				t.Errorf("replace_thing request path=%q body=%q", req.path, req.body)
			}
			if res := call(t, cs, "replace_thing", map[string]any{"id": "x", "title": "T"}); res.IsError {
				t.Fatalf("replace_thing: %s", textOf(res))
			}
			if req := api.last(t); string(req.body) != `{"title":"T"}` {
				t.Errorf("replace_thing body = %s", req.body)
			}

			// The flattened schema validates the call.
			for name, args := range map[string]map[string]any{
				"missing required": {"units": "metric"},
				"wrong type":       {"location": 5},
				"not in the enum":  {"location": "home", "units": "kelvin"},
				"unknown":          {"location": "home", "other": true},
				"old wrapper":      {"body": map[string]any{"location": "home"}},
			} {
				n := len(api.reqs)
				if res := call(t, cs, "create_thing", args); !res.IsError {
					t.Errorf("%s: no error", name)
				}
				if len(api.reqs) != n {
					t.Errorf("%s: the API was called", name)
				}
			}
		})
	}
}

func TestFlatBodyHandBuilt(t *testing.T) {
	t.Parallel()
	tool := mcpserver.Tool{Name: "post_any", Class: mcpserver.ClassWrite, Method: http.MethodPost, Path: "/any", Body: true, FlatBody: true}
	api := &capture{}
	s, err := mcpserver.New(nil, []mcpserver.Tool{tool}, mcpserver.InProcess(api))
	if err != nil {
		t.Fatal(err)
	}
	cs := connect(t, s.MCP())
	if res := call(t, cs, "post_any", map[string]any{"a": 1, "b": []string{"x"}}); res.IsError {
		t.Fatal(textOf(res))
	}
	if got := string(api.last(t).body); got != `{"a":1,"b":["x"]}` {
		t.Errorf("body = %s", got)
	}

	tool.Body = false
	if _, err := mcpserver.New(nil, []mcpserver.Tool{tool}, mcpserver.InProcess(api)); !errors.Is(err, mcpserver.ErrInvalidTool) || !strings.Contains(err.Error(), "FlatBody") {
		t.Errorf("FlatBody without Body: err = %v", err)
	}
}
