package mcpserver_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

// excludedDoc has a readable operation and one operation per way an input
// schema cannot be built. class is the x-mcp-class member of the latter.
func excludedDoc(class string) []byte {
	return []byte(`{"openapi":"3.1.0","paths":{
		"/items":{"get":{"operationId":"listItems","x-mcp-class":"read",
			"parameters":[{"name":"q","in":"query","schema":{"type":"string"}}]}},
		"/items/{id}/file":{
			"put":{"operationId":"uploadFile",` + class + `
				"requestBody":{"required":true,"content":{"multipart/form-data":{"schema":{"type":"object"}}}}},
			"post":{"operationId":"uploadBytes",` + class + `
				"requestBody":{"content":{"application/octet-stream":{}}}}},
		"/items/{id}/{part}":{
			"parameters":[{"in":"query"},{"name":"x","in":"query","schema":{"$ref":"other.json#/X"}}],
			"get":{"operationId":"badRefs",` + class + `
				"parameters":[{"name":"y","in":"query","schema":{"$ref":"#/components/schemas/Gone"}},
					{"name":"body","in":"query"}]},
			"post":{"operationId":"badBody",` + class + `
				"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Gone"}}}}}}
	}}`)
}

func TestFromOpenAPIExcluded(t *testing.T) {
	t.Parallel()
	excluded := []string{"upload_file", "upload_bytes", "bad_refs", "bad_body"}
	tests := []struct {
		name  string
		class string
		opts  []mcpserver.OpenAPIOption
	}{
		{name: "extension", class: `"x-mcp-class":"excluded",`},
		{
			name: "classifier",
			opts: []mcpserver.OpenAPIOption{mcpserver.WithClassifier(func(_ mcpserver.Operation, tl *mcpserver.Tool) bool {
				if tl.Class == "" {
					tl.Class = mcpserver.ClassExcluded
				}
				return true
			})},
		},
		{
			name:  "classifier overrides the extension, flat bodies",
			class: `"x-mcp-class":"write",`,
			opts: []mcpserver.OpenAPIOption{
				mcpserver.WithFlatBodies(),
				mcpserver.WithClassifier(func(op mcpserver.Operation, tl *mcpserver.Tool) bool {
					if op.ID != "listItems" {
						tl.Class = mcpserver.ClassExcluded
					}
					return true
				}),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tools, err := mcpserver.FromOpenAPI(excludedDoc(tt.class), tt.opts...)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, tl := range tools {
				if !slices.Contains(excluded, tl.Name) {
					if tl.InputSchema == nil || tl.InputSchema.Properties["q"] == nil {
						t.Errorf("%s: input schema = %v, want property q", tl.Name, tl.InputSchema)
					}
					continue
				}
				got = append(got, tl.Name)
				if tl.Class != mcpserver.ClassExcluded || tl.InputSchema != nil || tl.Body || tl.FlatBody || tl.BodyType != "" {
					t.Errorf("%s = %+v, want excluded without an input schema or body", tl.Name, tl)
				}
				for _, p := range tl.Params {
					if p.In != mcpserver.InPath {
						t.Errorf("%s: parameter %+v, want only path placeholders", tl.Name, p)
					}
				}
			}
			slices.Sort(got)
			if diff := cmp.Diff(slices.Sorted(slices.Values(excluded)), got); diff != "" {
				t.Errorf("excluded tools (-want +got):\n%s", diff)
			}

			srv, err := mcpserver.New(&mcp.Implementation{Name: "test", Version: "1"}, tools, mcpserver.InProcess(http.NotFoundHandler()))
			if err != nil {
				t.Fatal(err)
			}
			served := srv.Tools()
			if len(served) != 1 || served[0].Name != "list_items" {
				t.Errorf("served tools = %+v, want list_items only", served)
			}
		})
	}
}

func TestFromOpenAPIExcludedErrors(t *testing.T) {
	t.Parallel()
	const head = `{"openapi":"3.1.0","paths":{`
	tests := []struct {
		name, paths string
		opts        []mcpserver.OpenAPIOption
	}{
		{
			name: "duplicate name",
			paths: `"/a":{"get":{"operationId":"a","x-mcp-class":"read"}},
				"/b":{"get":{"operationId":"a","x-mcp-class":"excluded"}}`,
		},
		{name: "no name", paths: `"/a":{"get":{"x-mcp-class":"excluded"}}`},
		{name: "relative path", paths: `"a":{"get":{"operationId":"a","x-mcp-class":"excluded"}}`},
		{name: "unmatched brace", paths: `"/a/{id":{"get":{"operationId":"a","x-mcp-class":"excluded"}}`},
		{
			name:  "invalid method",
			paths: `"/a":{"get":{"operationId":"a"}}`,
			opts: []mcpserver.OpenAPIOption{mcpserver.WithClassifier(func(_ mcpserver.Operation, tl *mcpserver.Tool) bool {
				tl.Class, tl.Method = mcpserver.ClassExcluded, "NOPE"
				return true
			})},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := mcpserver.FromOpenAPI([]byte(head+tt.paths+"}}"), tt.opts...)
			if !errors.Is(err, mcpserver.ErrInvalidDocument) {
				t.Errorf("err = %v, want ErrInvalidDocument", err)
			}
		})
	}
}
