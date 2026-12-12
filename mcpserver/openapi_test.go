package mcpserver_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

func TestFromOpenAPIGolden(t *testing.T) {
	t.Parallel()
	tools := notesTools(t)
	got, err := json.MarshalIndent(tools, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "tools.golden.json", append(got, '\n'))
}

func TestFromOpenAPISelection(t *testing.T) {
	t.Parallel()
	names := func(tools []mcpserver.Tool) []string {
		var out []string
		for _, tl := range tools {
			out = append(out, tl.Name+":"+tl.Class.String())
		}
		return out
	}
	tests := []struct {
		name string
		opts []mcpserver.OpenAPIOption
		want []string
	}{
		{
			name: "extensions only",
			want: []string{"create_note:write", "delete_note:destructive", "edit_note:write", "get_note:read", "list_notes:read", "update_note:write"},
		},
		{
			name: "classifier adds and removes",
			opts: []mcpserver.OpenAPIOption{mcpserver.WithClassifier(func(op mcpserver.Operation, tl *mcpserver.Tool) bool {
				switch op.ID {
				case "reindex":
					tl.Class, tl.Name = mcpserver.ClassWrite, "rebuild_index"
					return true
				case "deleteNote":
					return false
				}
				return tl.Class != 0
			})},
			want: []string{"create_note:write", "edit_note:write", "get_note:read", "list_notes:read", "rebuild_index:write", "update_note:write"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if diff := cmp.Diff(tt.want, names(notesTools(t, tt.opts...))); diff != "" {
				t.Errorf("tools (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFromOpenAPIOptions(t *testing.T) {
	t.Parallel()
	find := func(tools []mcpserver.Tool, name string) mcpserver.Tool {
		for _, tl := range tools {
			if tl.Name == name {
				return tl
			}
		}
		t.Fatalf("no tool %s", name)
		return mcpserver.Tool{}
	}
	t.Run("header args", func(t *testing.T) {
		t.Parallel()
		tl := find(notesTools(t, mcpserver.WithHeaderArgs(map[string]string{"x-trace": "trace"})), "update_note")
		want := []mcpserver.Param{{Name: "id", In: "path"}, {Name: "trace", In: "header", Header: "X-Trace"}}
		if diff := cmp.Diff(want, tl.Params); diff != "" {
			t.Errorf("params (-want +got):\n%s", diff)
		}
	})
	t.Run("optional bodies", func(t *testing.T) {
		t.Parallel()
		edit := find(notesTools(t, mcpserver.WithOptionalBodies()), "edit_note")
		if len(edit.InputSchema.Required) != 1 || edit.InputSchema.Required[0] != "id" {
			t.Errorf("edit_note required = %v, want [id]: its body requires nothing", edit.InputSchema.Required)
		}
		create := find(notesTools(t, mcpserver.WithOptionalBodies()), "create_note")
		if !strings.Contains(strings.Join(create.InputSchema.Required, ","), "body") {
			t.Errorf("create_note required = %v, want body: NoteInput requires a title", create.InputSchema.Required)
		}
		edit = find(notesTools(t), "edit_note")
		if !strings.Contains(strings.Join(edit.InputSchema.Required, ","), "body") {
			t.Errorf("default edit_note required = %v, want body", edit.InputSchema.Required)
		}
	})
	t.Run("merge patch body type", func(t *testing.T) {
		t.Parallel()
		if got := find(notesTools(t), "edit_note").BodyType; got != "application/merge-patch+json" {
			t.Errorf("BodyType = %q", got)
		}
	})
}

func TestFromOpenAPILegacy(t *testing.T) {
	t.Parallel()
	doc := `{"openapi":"3.0.3","paths":{"/things":{"get":{"operationId":"list-things","x-mcp-class":"read",
		"parameters":[{"name":"after","in":"query","schema":{"type":"string","nullable":true}},
		{"name":"min","in":"query","schema":{"type":"number","minimum":5,"exclusiveMinimum":true}},
		{"name":"max","in":"query","schema":{"type":"number","maximum":9,"exclusiveMaximum":false}}]}}}}`
	tools, err := mcpserver.FromOpenAPI([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(tools[0].InputSchema.Properties)
	want := `{"after":{"type":["string","null"]},"max":{"type":"number","maximum":9},"min":{"type":"number","exclusiveMinimum":5}}`
	if string(got) != want {
		t.Errorf("properties = %s\nwant %s", got, want)
	}
	if tools[0].Name != "list_things" {
		t.Errorf("name = %q, want list_things", tools[0].Name)
	}
}

func TestFromOpenAPIErrors(t *testing.T) {
	t.Parallel()
	op := func(body string) string {
		return `{"openapi":"3.1.0","paths":{"/x/{id}":{"post":` + body + `}}}`
	}
	tests := []struct {
		name, doc, want string
	}{
		{"not JSON", `{`, "unexpected end"},
		{"swagger 2", `{"swagger":"2.0","paths":{}}`, "not 3.x"},
		{"bad class", op(`{"operationId":"a","x-mcp-class":"maybe"}`), "not read, write or destructive"},
		{"tool not a string", op(`{"operationId":"a","x-mcp-class":"read","x-mcp-tool":5}`), "x-mcp-tool must be a non-empty string"},
		{"no name", op(`{"x-mcp-class":"read","parameters":[{"name":"id","in":"path"}]}`), "needs a class and a name"},
		{"external ref", op(`{"operationId":"a","x-mcp-class":"read","parameters":[{"name":"id","in":"path","schema":{"$ref":"other.json#/X"}}]}`), "does not point at #/components/schemas"},
		{"missing ref", op(`{"operationId":"a","x-mcp-class":"read","parameters":[{"name":"id","in":"path","schema":{"$ref":"#/components/schemas/Gone"}}]}`), "missing schema"},
		{"not JSON body", op(`{"operationId":"a","x-mcp-class":"write","parameters":[{"name":"id","in":"path"}],"requestBody":{"content":{"text/plain":{}}}}`), "no JSON content type"},
		{"param named body", op(`{"operationId":"a","x-mcp-class":"write","parameters":[{"name":"id","in":"path"},{"name":"body","in":"query"}],"requestBody":{"content":{"application/json":{}}}}`), "named \"body\""},
		{"missing path param", op(`{"operationId":"a","x-mcp-class":"read"}`), "has no path parameter"},
		{"duplicate tool", `{"openapi":"3.1.0","paths":{"/a":{"get":{"x-mcp-tool":"t","x-mcp-class":"read"}},"/b":{"get":{"x-mcp-tool":"t","x-mcp-class":"read"}}}}`, "are both tool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := mcpserver.FromOpenAPI([]byte(tt.doc))
			if !errors.Is(err, mcpserver.ErrInvalidDocument) {
				t.Fatalf("err = %v, want ErrInvalidDocument", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func FuzzFromOpenAPI(f *testing.F) {
	f.Add([]byte(`{"openapi":"3.0.0","paths":{"/a/{x}":{"parameters":[{"$ref":"#/components/parameters/X"}],"get":{"x-mcp-class":"read","operationId":"a"}}},"components":{"parameters":{"X":{"name":"x","in":"path","schema":{"$ref":"#/components/schemas/S"}}},"schemas":{"S":{"type":"string","nullable":true}}}}`))
	f.Add([]byte(`{"openapi":"3.1.0","paths":{"/b":{"post":{"x-mcp-class":"write","x-mcp-tool":"b","requestBody":{"$ref":"#/components/requestBodies/R"}}}},"components":{"requestBodies":{"R":{"$ref":"#/components/requestBodies/R"}}}}`))
	f.Fuzz(func(t *testing.T, doc []byte) {
		tools, err := mcpserver.FromOpenAPI(doc)
		if err != nil {
			return
		}
		// Whatever the document says, a tool it yields can be served.
		if _, err := mcpserver.New(nil, tools, mcpserver.InProcess(http.NotFoundHandler())); err != nil {
			t.Fatalf("FromOpenAPI gave a tool New refuses: %v", err)
		}
	})
}

func TestParseClass(t *testing.T) {
	t.Parallel()
	for _, c := range []mcpserver.Class{mcpserver.ClassRead, mcpserver.ClassWrite, mcpserver.ClassDestructive} {
		got, ok := mcpserver.ParseClass(strings.ToUpper(c.String()))
		if !ok || got != c {
			t.Errorf("ParseClass(%q) = %v, %v", c.String(), got, ok)
		}
	}
	if _, ok := mcpserver.ParseClass("none"); ok {
		t.Error("ParseClass(none) succeeded")
	}
	if s := mcpserver.Class(0).String(); s != "" {
		t.Errorf("Class(0).String() = %q", s)
	}
}
