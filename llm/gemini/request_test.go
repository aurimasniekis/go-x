package gemini_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

var weatherTool = core.Tool{
	Name: "get_weather", Description: "Weather for a city.",
	Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
}

func goldenRequests() map[string]*core.Request {
	return map[string]*core.Request{
		"basic": {
			Model:    "gemini-2.5-flash",
			System:   []core.Part{core.Text("You are terse."), core.Text("Answer in English.")},
			Messages: []core.Message{core.User("What is 2+2?")},
		},
		"model_prefix_and_sampling": {
			Model: "models/gemini-2.5-pro", Messages: []core.Message{core.User("Hi")},
			MaxOutputTokens: new(256), Temperature: new(0.5), TopP: new(0.9), TopK: new(40),
			Stop: []string{"END"}, Seed: new(int64(7)),
		},
		"tools_forced": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Weather in Paris?")},
			Tools: []core.Tool{
				weatherTool,
				{Kind: core.ToolBuiltin, Name: "search", Raw: json.RawMessage(`{"googleSearch":{}}`)},
			},
			ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "get_weather"},
		},
		"tool_choice_modes": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("x")},
			Tools: []core.Tool{weatherTool}, ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceRequired},
		},
		"media": {
			Model: "gemini-2.5-flash",
			Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{
				core.Text("Compare these."),
				core.Image("image/png", []byte("png-bytes")),
				core.ImageURL("https://example.com/cat.jpg"),
				core.Document("application/pdf", []byte("%PDF"), "report"),
				{Kind: core.PartImage, Media: &core.Media{FileID: "files/abc", MIME: "image/jpeg"}},
			}}},
		},
		"tool_round_trip": {
			Model: "gemini-2.5-flash",
			Messages: []core.Message{
				core.User("Weather in Paris and the time?"),
				{Role: core.RoleAssistant, Parts: []core.Part{
					{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: "thinking", Summary: true}},
					core.ToolCallPart("gemini_call_1_get_weather", "get_weather", json.RawMessage(`{"city":"Paris"}`)),
					{Kind: core.PartSealed, Sealed: &core.Sealed{Family: "gemini", Type: "thought_signature", Data: "c2ln"}},
					core.ToolCallPart("real-id", "get_time", nil),
				}},
				{Role: core.RoleTool, Parts: []core.Part{
					core.ToolResultText("gemini_call_1_get_weather", `{"temp_c":21}`, false),
					core.ToolResultText("real-id", "clock broke", true),
				}},
				core.User("Summarize."),
			},
			Tools: []core.Tool{weatherTool},
		},
		"structured_output": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Give me a person.")},
			ResponseFormat: &core.ResponseFormat{
				Kind: core.FormatJSONSchema, Name: "person", Strict: true,
				Schema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
			},
		},
		"json_object": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Give me JSON.")},
			ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONObject},
		},
		"reasoning_effort": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Think.")},
			Reasoning: &core.ReasoningConfig{Effort: core.EffortHigh, Summary: true},
		},
		"reasoning_budget": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Think.")},
			Reasoning: &core.ReasoningConfig{Effort: core.EffortLow, BudgetTokens: new(1500)},
		},
		"reasoning_adaptive": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Think.")},
			Reasoning: &core.ReasoningConfig{Adaptive: true, Summary: true},
		},
		"reasoning_disabled": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Think.")},
			Reasoning: &core.ReasoningConfig{Enabled: new(false), Summary: true},
		},
		"system_in_conversation": {
			Model:  "gemini-2.5-flash",
			System: []core.Part{core.Text("First.")},
			Messages: []core.Message{
				core.User("a"),
				{Role: core.RoleDeveloper, Parts: []core.Part{core.Text("Second.")}},
				core.User("b"), core.Assistant("c"), core.User("d"),
			},
		},
		"extra_overrides": {
			Model: "gemini-2.5-flash", Messages: []core.Message{core.User("x")},
			Temperature: new(0.1),
			Extra: map[string]json.RawMessage{
				"cachedContent":    json.RawMessage(`"cachedContents/abc"`),
				"generationConfig": json.RawMessage(`{"temperature":1.5}`),
			},
		},
	}
}

func TestRequestGolden(t *testing.T) {
	t.Parallel()
	for name, req := range goldenRequests() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, reply(okJSON, ""))
			if _, err := a.client(t).Generate(t.Context(), req); err != nil {
				t.Fatalf("Generate: %v", err)
			}
			var got bytes.Buffer
			if err := json.Indent(&got, a.last(t).Body, "", "  "); err != nil {
				t.Fatal(err)
			}
			got.WriteByte('\n')
			path := filepath.Join("testdata", "golden", name+".json")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got.Bytes(), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Errorf("request body differs from %s (rerun with -update to accept)\ngot:\n%s\nwant:\n%s", path, got.Bytes(), want)
			}
		})
	}
}

func TestRequestURLAndHeaders(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		model     string
		stream    bool
		wantPath  string
		wantQuery string
	}{
		{"generate", "gemini-2.5-flash", false, "/v1beta/models/gemini-2.5-flash:generateContent", ""},
		{"stream", "gemini-2.5-flash", true, "/v1beta/models/gemini-2.5-flash:streamGenerateContent", "alt=sse"},
		{"prefixed model", "models/gemini-2.5-pro", false, "/v1beta/models/gemini-2.5-pro:generateContent", ""},
		{"tuned model", "tunedModels/my-model", false, "/v1beta/tunedModels/my-model:generateContent", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, reply(okJSON, "data: "+okJSON+"\n\n"))
			c := a.client(t)
			req := simpleRequest()
			req.Model = tc.model
			var err error
			if tc.stream {
				_, err = core.Collect(c.Stream(t.Context(), req))
			} else {
				_, err = c.Generate(t.Context(), req)
			}
			if err != nil {
				t.Fatal(err)
			}
			got := a.last(t)
			if got.Method != http.MethodPost || got.Path != tc.wantPath || got.Query != tc.wantQuery {
				t.Errorf("request = %s %s?%s, want POST %s?%s", got.Method, got.Path, got.Query, tc.wantPath, tc.wantQuery)
			}
			if h := got.Header.Get("x-goog-api-key"); h != "test-key" {
				t.Errorf("x-goog-api-key = %q, want test-key", h)
			}
			if h := got.Header.Get("Content-Type"); h != "application/json" {
				t.Errorf("Content-Type = %q", h)
			}
			wantAccept := map[bool]string{true: "text/event-stream", false: "application/json"}[tc.stream]
			if h := got.Header.Get("Accept"); h != wantAccept {
				t.Errorf("Accept = %q, want %q", h, wantAccept)
			}
		})
	}
}

func TestLosses(t *testing.T) {
	t.Parallel()
	base := func(f func(r *core.Request)) *core.Request {
		r := simpleRequest()
		f(r)
		return r
	}
	tests := []struct {
		name string
		req  *core.Request
		want map[string]core.Severity
	}{
		{"hints", base(func(r *core.Request) {
			r.CacheKey, r.ServiceTier, r.User = "k", "priority", "u"
			r.Metadata = map[string]string{"a": "b"}
		}), map[string]core.Severity{
			"cache_key": core.SeverityDrop, "service_tier": core.SeverityDrop, "user": core.SeverityDrop, "metadata": core.SeverityDrop,
		}},
		{
			"effort", base(func(r *core.Request) { r.Reasoning = &core.ReasoningConfig{Effort: core.EffortMedium} }),
			map[string]core.Severity{"reasoning.effort": core.SeverityApproximate},
		},
		{
			"unknown effort", base(func(r *core.Request) { r.Reasoning = &core.ReasoningConfig{Effort: "extreme"} }),
			map[string]core.Severity{"reasoning.effort": core.SeverityDrop},
		},
		{"effort none is exact", base(func(r *core.Request) { r.Reasoning = &core.ReasoningConfig{Effort: core.EffortNone} }), nil},
		{"strict and serial tools", base(func(r *core.Request) {
			r.Tools = []core.Tool{{Name: "t", Strict: true}}
			r.ParallelToolCalls = new(false)
		}), map[string]core.Severity{"tool.strict": core.SeverityApproximate, "parallel_tool_calls": core.SeverityApproximate}},
		{
			"tool choice without tools", base(func(r *core.Request) { r.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceRequired} }),
			map[string]core.Severity{"tool_choice": core.SeverityDrop},
		},
		{"none without tools is fine", base(func(r *core.Request) { r.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceNone} }), nil},
		{"unknown tool choice", base(func(r *core.Request) {
			r.Tools = []core.Tool{{Name: "t"}}
			r.ToolChoice = &core.ToolChoice{Mode: "weird"}
		}), map[string]core.Severity{"tool_choice": core.SeverityDrop}},
		{"foreign sealed state", base(func(r *core.Request) {
			r.Messages = []core.Message{core.User("a"), {Role: core.RoleAssistant, Parts: []core.Part{
				core.Text("b"), {Kind: core.PartSealed, Sealed: &core.Sealed{Family: "anthropic", Type: "signature", Data: "x"}},
			}}, core.User("c")}
		}), map[string]core.Severity{"sealed.anthropic": core.SeverityDrop}},
		{"non-text system and tool result parts", base(func(r *core.Request) {
			r.System = []core.Part{core.Text("s"), core.Image("image/png", []byte("x"))}
			r.Messages = []core.Message{
				{Role: core.RoleAssistant, Parts: []core.Part{core.ToolCallPart("c1", "t", nil)}},
				{Role: core.RoleTool, Parts: []core.Part{{Kind: core.PartToolResult, ToolResult: &core.ToolResult{
					CallID: "c1", Content: []core.Part{core.Text("ok"), core.Image("image/png", []byte("x"))},
				}}}},
			}
		}), map[string]core.Severity{"system.image": core.SeverityDrop, "tool_result.image": core.SeverityDrop}},
		{"system message in conversation", base(func(r *core.Request) {
			r.Messages = []core.Message{core.User("a"), {Role: core.RoleSystem, Parts: []core.Part{core.Text("s")}}}
		}), map[string]core.Severity{"messages.system_role": core.SeverityApproximate}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, reply(okJSON, "data: "+okJSON+"\n\n"))
			c := a.client(t)
			resp, err := c.Generate(t.Context(), tc.req)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			streamed, err := core.Collect(c.Stream(t.Context(), tc.req))
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			for label, got := range map[string][]core.Loss{"Generate": resp.Losses, "Stream": streamed.Losses} {
				have := map[string]core.Severity{}
				for _, l := range got {
					have[l.Feature] = l.Severity
				}
				if len(have) != len(tc.want) {
					t.Errorf("%s losses = %v, want %v", label, have, tc.want)
				}
				for f, sev := range tc.want {
					if have[f] != sev {
						t.Errorf("%s loss %q = %q, want %q", label, f, have[f], sev)
					}
				}
			}
		})
	}
}

func TestRejectLoss(t *testing.T) {
	t.Parallel()
	a := newAPI(t, reply(okJSON, "data: "+okJSON+"\n\n"))
	c := a.client(t)
	req := simpleRequest()
	req.Tools = []core.Tool{{Kind: core.ToolBuiltin, Name: "search"}}

	_, err := c.Generate(t.Context(), req)
	var le *core.LossError
	if !errors.As(err, &le) || !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("Generate error = %v, want a *core.LossError matching ErrUnsupported", err)
	}
	if _, err := core.Collect(c.Stream(t.Context(), req)); !errors.As(err, &le) {
		t.Errorf("Stream error = %v, want a *core.LossError", err)
	}
	if n := a.count(); n != 0 {
		t.Errorf("the API received %d requests for a rejected request, want 0", n)
	}

	req.AllowLosses = true
	resp, err := c.Generate(t.Context(), req)
	if err != nil {
		t.Fatalf("Generate with AllowLosses: %v", err)
	}
	if len(resp.Losses) != 1 || resp.Losses[0].Severity != core.SeverityReject {
		t.Errorf("losses = %v, want the reject loss reported", resp.Losses)
	}
}

func TestInvalidRequests(t *testing.T) {
	t.Parallel()
	call := core.Message{Role: core.RoleAssistant, Parts: []core.Part{core.ToolCallPart("c1", "t", nil)}}
	tests := []struct {
		name string
		edit func(r *core.Request)
		want string
	}{
		{"inline media without MIME", func(r *core.Request) {
			r.Messages = []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Kind: core.PartImage, Media: &core.Media{Data: []byte("x")}}}}}
		}, "MIME"},
		{"media without source", func(r *core.Request) {
			r.Messages = []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Kind: core.PartDocument, Media: &core.Media{MIME: "application/pdf"}}}}}
		}, "no data"},
		{"tool result for unknown call", func(r *core.Request) {
			r.Messages = []core.Message{core.User("a"), {Role: core.RoleTool, Parts: []core.Part{core.ToolResultText("nope", "x", false)}}}
		}, "nope"},
		{"tool result before its call", func(r *core.Request) {
			r.Messages = []core.Message{{Role: core.RoleTool, Parts: []core.Part{core.ToolResultText("c1", "x", false)}}, call}
		}, "c1"},
		{"invalid call arguments", func(r *core.Request) {
			r.Messages = []core.Message{{Role: core.RoleAssistant, Parts: []core.Part{core.ToolCallPart("c", "t", json.RawMessage("{oops"))}}}
		}, "not valid JSON"},
		{"only system messages", func(r *core.Request) {
			r.Messages = []core.Message{{Role: core.RoleSystem, Parts: []core.Part{core.Text("x")}}}
		}, "no content"},
		{"unknown role", func(r *core.Request) {
			r.Messages = []core.Message{{Role: "robot", Parts: []core.Part{core.Text("x")}}}
		}, "robot"},
		{"invalid tool schema", func(r *core.Request) { r.Tools = []core.Tool{{Name: "t", Parameters: json.RawMessage("{")}} }, "parameters"},
		{"invalid builtin tool", func(r *core.Request) {
			r.Tools = []core.Tool{{Kind: core.ToolBuiltin, Name: "b", Raw: json.RawMessage("{")}}
		}, "raw definition"},
		{"unknown tool kind", func(r *core.Request) { r.Tools = []core.Tool{{Kind: "magic", Name: "m"}} }, "magic"},
		{"schema format without schema", func(r *core.Request) { r.ResponseFormat = &core.ResponseFormat{Kind: core.FormatJSONSchema} }, "Schema"},
		{"unknown format", func(r *core.Request) { r.ResponseFormat = &core.ResponseFormat{Kind: "yaml"} }, "yaml"},
		{"invalid Extra", func(r *core.Request) { r.Extra = map[string]json.RawMessage{"x": json.RawMessage("{")} }, "Extra"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, reply(okJSON, ""))
			req := simpleRequest()
			tc.edit(req)
			_, err := a.client(t).Generate(t.Context(), req)
			if !errors.Is(err, core.ErrInvalidRequest) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want an invalid request error mentioning %q", err, tc.want)
			}
			if a.count() != 0 {
				t.Error("an invalid request reached the API")
			}
		})
	}
}
