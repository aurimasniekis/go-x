package openaichat_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openaichat"
)

var update = flag.Bool("update", false, "rewrite the golden request bodies")

// capture is a handler that records the request body and answers with a
// minimal valid reply.
type capture struct {
	mu     sync.Mutex
	body   []byte
	header http.Header
}

// Body returns the last request body, nil before any request.
func (c *capture) Body() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.body
}

// Header returns the last request's headers.
func (c *capture) Header() http.Header {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.header
}

func (c *capture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.body, c.header = body, r.Header.Clone()
	c.mu.Unlock()
	var req struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	if req.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
}

var weatherTool = core.Tool{
	Name: "get_weather", Description: "Weather for a city.", Strict: true,
	Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
}

func goldenRequests() map[string]struct {
	dialect openaichat.Dialect
	req     *core.Request
	stream  bool
} {
	type tc = struct {
		dialect openaichat.Dialect
		req     *core.Request
		stream  bool
	}
	return map[string]tc{
		"openai_full": {dialect: openaichat.OpenAI(), req: &core.Request{
			Model:             "gpt-example",
			System:            []core.Part{core.Text("Be brief."), core.Text("Answer in English.")},
			Messages:          []core.Message{core.User("Weather in Paris?")},
			Tools:             []core.Tool{weatherTool},
			ToolChoice:        &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "get_weather"},
			ParallelToolCalls: new(false),
			MaxOutputTokens:   new(300), Temperature: new(0.2), TopP: new(0.9), Stop: []string{"END"}, Seed: new(int64(7)),
			ResponseFormat: &core.ResponseFormat{
				Kind: core.FormatJSONSchema, Name: "answer", Strict: true,
				Schema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`),
			},
			Reasoning: &core.ReasoningConfig{Effort: core.EffortHigh},
			CacheKey:  "k1", ServiceTier: "flex", User: "u1", Metadata: map[string]string{"run": "r1"},
		}},
		"openai_history": {dialect: openaichat.OpenAI(), req: &core.Request{
			Model: "gpt-example",
			Messages: []core.Message{
				{Role: core.RoleDeveloper, Parts: []core.Part{core.Text("Developer note.")}},
				{Role: core.RoleUser, Parts: []core.Part{
					core.Text("Describe these."),
					core.Image("image/png", []byte("png-bytes")),
					core.ImageURL("https://example.com/cat.png"),
					core.Document("application/pdf", []byte("pdf-bytes"), "report.pdf"),
				}},
				{Role: core.RoleAssistant, Parts: []core.Part{
					{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: "not replayed to OpenAI"}},
					core.Text("Calling."),
					core.ToolCallPart("call_1", "get_weather", json.RawMessage(`{"city":"Paris"}`)),
					core.ToolCallPart("call_2", "get_time", nil),
				}},
				{Role: core.RoleTool, Parts: []core.Part{
					core.ToolResultText("call_1", "18C", false), core.ToolResultText("call_2", "noon", false),
				}},
				core.User("Thanks."),
			},
			Tools: []core.Tool{weatherTool, {Kind: core.ToolBuiltin, Name: "search", Raw: json.RawMessage(`{"type":"web_search_preview"}`)}},
		}},
		"deepseek_thinking": {dialect: openaichat.DeepSeek(), req: &core.Request{
			Model: "deepseek-example",
			Messages: []core.Message{
				core.User("Weather?"),
				{Role: core.RoleAssistant, Parts: []core.Part{
					{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: "I should call the tool."}},
					core.ToolCallPart("call_1", "get_weather", json.RawMessage(`{"city":"Paris"}`)),
				}},
				{Role: core.RoleTool, Parts: []core.Part{core.ToolResultText("call_1", "18C", false)}},
			},
			Tools:           []core.Tool{weatherTool},
			MaxOutputTokens: new(500), Reasoning: &core.ReasoningConfig{Effort: core.EffortMedium},
			ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONObject},
		}},
		"deepseek_thinking_off": {dialect: openaichat.DeepSeek(), req: &core.Request{
			Model: "deepseek-example", Messages: []core.Message{core.User("hi")},
			Reasoning: &core.ReasoningConfig{Enabled: new(false)},
		}},
		"openrouter_routing": {dialect: openaichat.OpenRouter(), req: &core.Request{
			Model: "vendor/model", Messages: []core.Message{core.User("hi")},
			MaxOutputTokens: new(100), TopK: new(40),
			Reasoning: &core.ReasoningConfig{BudgetTokens: new(2000)},
			Extra: map[string]json.RawMessage{"provider": openaichat.OpenRouterRouting(openaichat.Routing{
				Order: []string{"alpha", "beta"}, AllowFallbacks: new(false), DataCollection: "deny",
			})},
		}},
		"openrouter_effort": {dialect: openaichat.OpenRouter(), req: &core.Request{
			Model: "vendor/model", Messages: []core.Message{core.User("hi")},
			Reasoning: &core.ReasoningConfig{Effort: core.EffortLow},
		}},
		"ollama_stream": {dialect: openaichat.Ollama(), stream: true, req: &core.Request{
			Model: "llama-example", System: []core.Part{core.Text("Be brief.")},
			Messages:        []core.Message{core.User("hi")},
			MaxOutputTokens: new(64), Reasoning: &core.ReasoningConfig{BudgetTokens: new(100)},
		}},
		"vllm_extra_override": {dialect: openaichat.VLLM(), req: &core.Request{
			Model: "local", Messages: []core.Message{core.User("hi")}, TopK: new(20),
			Extra: map[string]json.RawMessage{"temperature": json.RawMessage("0.5"), "guided_json": json.RawMessage(`{"type":"object"}`)},
		}},
	}
}

func TestGoldenRequests(t *testing.T) {
	t.Parallel()
	for name, tt := range goldenRequests() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := &capture{}
			c := newClient(t, tt.dialect, rec)
			var err error
			if tt.stream {
				_, err = core.Collect(c.Stream(t.Context(), tt.req))
			} else {
				_, err = c.Generate(t.Context(), tt.req)
			}
			if err != nil {
				t.Fatal(err)
			}
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, rec.Body(), "", "  "); err != nil {
				t.Fatalf("request body is not JSON: %v", err)
			}
			pretty.WriteByte('\n')
			path := filepath.Join("testdata", "golden", name+".json")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, pretty.Bytes(), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run go test -update to create it)", err)
			}
			if !bytes.Equal(pretty.Bytes(), want) {
				t.Errorf("request body differs from %s:\n%s", path, pretty.String())
			}
		})
	}
}

func TestRequestHeaders(t *testing.T) {
	t.Parallel()
	rec := &capture{}
	c := newClient(t, openaichat.OpenRouter(), rec, openaichat.WithHeaders(http.Header{
		"Http-Referer": {"https://example.com"}, "X-Title": {"Example"}, "Authorization": {"Bearer attacker"},
	}))
	if _, err := c.Generate(t.Context(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	h := rec.Header()
	if got := h.Get("Authorization"); got != "Bearer test-key" {
		t.Errorf("Authorization = %q, want the configured key", got)
	}
	if h.Get("HTTP-Referer") != "https://example.com" || h.Get("X-Title") != "Example" {
		t.Errorf("custom headers missing: %v", h)
	}
	if h.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q", h.Get("Content-Type"))
	}
}

func TestLosses(t *testing.T) {
	t.Parallel()
	schema := &core.ResponseFormat{Kind: core.FormatJSONSchema, Schema: json.RawMessage(`{"type":"object"}`)}
	tests := []struct {
		name    string
		dialect openaichat.Dialect
		req     func(*core.Request)
		feature string
		sev     core.Severity
	}{
		{"json schema on DeepSeek", openaichat.DeepSeek(), func(r *core.Request) { r.ResponseFormat = schema }, "response_format.json_schema", core.SeverityReject},
		{"document on DeepSeek", openaichat.DeepSeek(), func(r *core.Request) {
			r.Messages = []core.Message{{Role: core.RoleUser, Parts: []core.Part{core.Document("application/pdf", []byte("x"), "")}}}
		}, "document", core.SeverityReject},
		{"image by file ID", openaichat.OpenAI(), func(r *core.Request) {
			r.Messages = []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Kind: core.PartImage, Media: &core.Media{FileID: "file_1"}}}}}
		}, "image.file_id", core.SeverityReject},
		{"document by URL", openaichat.OpenAI(), func(r *core.Request) {
			r.Messages = []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Kind: core.PartDocument, Media: &core.Media{URL: "https://example.com/a.pdf"}}}}}
		}, "document.url", core.SeverityReject},
		{"builtin tool without definition", openaichat.OpenAI(), func(r *core.Request) {
			r.Tools = []core.Tool{{Kind: core.ToolBuiltin, Name: "search"}}
		}, "tool.search", core.SeverityReject},
		{"top_k on OpenAI", openaichat.OpenAI(), func(r *core.Request) { r.TopK = new(5) }, "top_k", core.SeverityDrop},
		{"cache key on Ollama", openaichat.Ollama(), func(r *core.Request) { r.CacheKey = "k" }, "cache_key", core.SeverityDrop},
		{"service tier on DeepSeek", openaichat.DeepSeek(), func(r *core.Request) { r.ServiceTier = "flex" }, "service_tier", core.SeverityDrop},
		{"metadata on xAI", openaichat.XAI(), func(r *core.Request) { r.Metadata = map[string]string{"a": "b"} }, "metadata", core.SeverityDrop},
		{"reasoning on LM Studio", openaichat.LMStudio(), func(r *core.Request) {
			r.Reasoning = &core.ReasoningConfig{Effort: core.EffortLow}
		}, "reasoning", core.SeverityDrop},
		{"summary", openaichat.OpenAI(), func(r *core.Request) {
			r.Reasoning = &core.ReasoningConfig{Effort: core.EffortLow, Summary: true}
		}, "reasoning.summary", core.SeverityDrop},
		{"encrypted reasoning", openaichat.OpenAI(), func(r *core.Request) {
			r.Reasoning = &core.ReasoningConfig{IncludeEncrypted: true, Effort: core.EffortLow}
		}, "reasoning.include_encrypted", core.SeverityDrop},
		{"adaptive reasoning", openaichat.OpenAI(), func(r *core.Request) {
			r.Reasoning = &core.ReasoningConfig{Adaptive: true}
		}, "reasoning.adaptive", core.SeverityDrop},
		{"budget on OpenAI", openaichat.OpenAI(), func(r *core.Request) {
			r.Reasoning = &core.ReasoningConfig{BudgetTokens: new(3000)}
		}, "reasoning.budget_tokens", core.SeverityApproximate},
		{"effort on DeepSeek", openaichat.DeepSeek(), func(r *core.Request) {
			r.Reasoning = &core.ReasoningConfig{Effort: core.EffortMedium}
		}, "reasoning.effort", core.SeverityApproximate},
		{"sealed state", openaichat.OpenAI(), func(r *core.Request) {
			r.Messages = append(r.Messages, core.Message{Role: core.RoleAssistant, Parts: []core.Part{
				{Kind: core.PartSealed, Sealed: &core.Sealed{Family: "anthropic", Data: "sig"}}, core.Text("x"),
			}})
		}, "assistant.sealed", core.SeverityDrop},
		{"tool error flag", openaichat.OpenAI(), func(r *core.Request) {
			r.Messages = append(r.Messages, core.Message{Role: core.RoleTool, Parts: []core.Part{core.ToolResultText("c", "boom", true)}})
		}, "tool_result.is_error", core.SeverityApproximate},
		{"image in tool result", openaichat.OpenAI(), func(r *core.Request) {
			r.Messages = append(r.Messages, core.Message{Role: core.RoleTool, Parts: []core.Part{{
				Kind: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "c", Content: []core.Part{core.Image("image/png", []byte("x"))}},
			}}})
		}, "tool_result.image", core.SeverityDrop},
		{"image in system prompt", openaichat.OpenAI(), func(r *core.Request) {
			r.System = []core.Part{core.Image("image/png", []byte("x"))}
		}, "system.image", core.SeverityDrop},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := simpleRequest()
			tt.req(req)
			rec := &capture{}
			c := newClient(t, tt.dialect, rec)
			resp, err := c.Generate(t.Context(), req)
			if tt.sev == core.SeverityReject {
				var le *core.LossError
				if !errors.As(err, &le) || !errors.Is(err, core.ErrUnsupported) {
					t.Fatalf("Generate error = %v, want a *core.LossError matching ErrUnsupported", err)
				}
				if rec.Body() != nil {
					t.Error("a rejected request still reached the server")
				}
				req.AllowLosses = true
				resp, err = c.Generate(t.Context(), req)
			}
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			i := slices.IndexFunc(resp.Losses, func(l core.Loss) bool { return l.Feature == tt.feature })
			if i < 0 {
				t.Fatalf("losses = %+v, want one for %q", resp.Losses, tt.feature)
			}
			if got := resp.Losses[i].Severity; got != tt.sev {
				t.Errorf("severity = %q, want %q", got, tt.sev)
			}
		})
	}
}

func TestJSONSchemaFallsBackToJSONObject(t *testing.T) {
	t.Parallel()
	rec := &capture{}
	c := newClient(t, openaichat.DeepSeek(), rec)
	req := simpleRequest()
	req.AllowLosses = true
	req.ResponseFormat = &core.ResponseFormat{Kind: core.FormatJSONSchema, Schema: json.RawMessage(`{}`)}
	if _, err := c.Generate(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var body struct {
		ResponseFormat struct {
			Type string `json:"type"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal(rec.Body(), &body); err != nil || body.ResponseFormat.Type != "json_object" {
		t.Errorf("response_format = %s (%v), want json_object", rec.Body(), err)
	}
}

func TestInvalidRequests(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		req  *core.Request
	}{
		{"nil request", nil},
		{"image data without MIME", &core.Request{Model: "m", Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Kind: core.PartImage, Media: &core.Media{Data: []byte("x")}}}}}}},
		{"document data without MIME", &core.Request{Model: "m", Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Kind: core.PartDocument, Media: &core.Media{Data: []byte("x")}}}}}}},
		{"unknown role", &core.Request{Model: "m", Messages: []core.Message{{Role: "wizard", Parts: []core.Part{core.Text("x")}}}}},
		{"invalid extra JSON", &core.Request{Model: "m", Messages: []core.Message{core.User("x")}, Extra: map[string]json.RawMessage{"x": json.RawMessage("{")}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &capture{}
			c := newClient(t, openaichat.OpenAI(), rec)
			for name, call := range map[string]func() error{
				"Generate": func() error { _, err := c.Generate(t.Context(), tt.req); return err },
				"Stream":   func() error { _, err := core.Collect(c.Stream(t.Context(), tt.req)); return err },
			} {
				err := call()
				var ce *core.Error
				if !errors.As(err, &ce) || ce.Kind != core.ErrorKindInvalidRequest || ce.Provider != "openai" {
					t.Errorf("%s error = %v, want an invalid_request error from openai", name, err)
				}
			}
			if rec.Body() != nil {
				t.Error("an invalid request reached the server")
			}
		})
	}
}
