package anthropic_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
)

// FuzzGenerate feeds arbitrary bytes to the non-stream response parser.
// Whatever the server sends, Generate returns a response or an error and
// never panics.
func FuzzGenerate(f *testing.F) {
	for _, s := range []string{
		"",
		okMessage,
		`{"content":[{"type":"thinking","thinking":"t","signature":"s"},{"type":"redacted_thinking","data":"d"},{"type":"tool_use","id":"x","name":"n","input":{}},{"type":"mystery"}],"stop_reason":"tool_use"}`,
		`{"content":null,"usage":{"input_tokens":-1}}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data string) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, data)
		}))
		defer srv.Close()
		c := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client()))
		_, _ = c.Generate(t.Context(), &core.Request{Model: "m", Messages: []core.Message{core.User("x")}})
	})
}

// FuzzBuild feeds arbitrary tool call IDs, names, arguments and schemas to
// the request builder through a rejecting server: a request is built into
// valid JSON or refused with an error, never a panic.
func FuzzBuild(f *testing.F) {
	f.Add("a.b", "fn", `{"x":1}`, `{"type":"object"}`)
	f.Add("", "", "", "")
	f.Add("\xff", "n", "{", "[")
	f.Fuzz(func(t *testing.T, id, name, args, schema string) {
		var body []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ = io.ReadAll(r.Body)
			_, _ = io.WriteString(w, okMessage)
		}))
		defer srv.Close()
		c := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client()))
		req := &core.Request{
			Model: "m",
			Messages: []core.Message{
				core.User("x"),
				{Role: core.RoleAssistant, Parts: []core.Part{core.ToolCallPart(id, name, json.RawMessage(args))}},
				{Role: core.RoleTool, Parts: []core.Part{core.ToolResultText(id, "r", false)}},
			},
			Tools:          []core.Tool{{Name: name, Parameters: json.RawMessage(schema)}},
			ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONSchema, Schema: json.RawMessage(schema)},
		}
		if _, err := c.Generate(t.Context(), req); err == nil && !json.Valid(body) {
			t.Fatalf("sent invalid JSON: %q", body)
		}
	})
}

// FuzzStream feeds arbitrary bytes to the stream decoder. Whatever the
// server sends, the stream must end (an event stream or an error, never a
// panic or a hang), and a successful Collect must be internally valid.
func FuzzStream(f *testing.F) {
	for _, s := range []string{
		"",
		"event: ping\ndata: {}\n\n",
		"data: {\"type\":\"message_start\",\"message\":{\"id\":\"m\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n",
		"data: {\"type\":\"message_start\",\"message\":{}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0}\n\n",
		"data: {\"type\":\"message_start\",\"message\":{}}\n\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"signature\":\"s\"}}\n\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\ndata: {\"type\":\"message_stop\"}\n\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data string) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, data)
		}))
		defer srv.Close()
		c := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client()),
			anthropic.WithMaxEventSize(1<<16))
		req := &core.Request{Model: "m", Messages: []core.Message{core.User(strings.Repeat("x", 3))}}
		resp, err := core.Collect(c.Stream(t.Context(), req))
		if err == nil && resp.Stop == "" {
			t.Fatalf("a successful stream has no stop reason: %+v", resp)
		}
	})
}
