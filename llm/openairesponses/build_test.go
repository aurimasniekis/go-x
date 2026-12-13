package openairesponses_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

var update = flag.Bool("update", false, "rewrite the golden request bodies in testdata/golden")

func schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`)
}

type goldenCase struct {
	name   string
	opts   []openairesponses.Option
	req    *core.Request
	losses []string // expected loss features
}

func goldenCases() []goldenCase {
	call := core.ToolCallPart("call_1", "get_weather", json.RawMessage(`{"city":"Paris"}`))
	return []goldenCase{
		{name: "minimal", req: &core.Request{Model: "m", Messages: []core.Message{core.User("Hello <b>&</b>")}}},
		{
			name: "system_tools_choice",
			req: &core.Request{
				Model:  "m",
				System: []core.Part{core.Text("Be terse."), core.Text("Be kind.").WithCache(core.CacheControl{})},
				Messages: []core.Message{
					{Role: core.RoleDeveloper, Parts: []core.Part{core.Text("Prefer metric units.")}},
					core.User("Weather?"),
				},
				Tools: []core.Tool{
					{Name: "get_weather", Description: "Weather for a city.", Parameters: schema(), Strict: true},
					{Name: "ping"},
					{Kind: core.ToolBuiltin, Name: "web_search", Raw: json.RawMessage(`{"type":"web_search"}`)},
				},
				ToolChoice:        &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "get_weather"},
				ParallelToolCalls: new(false),
			},
		},
		{
			name: "sampling_and_hints",
			req: &core.Request{
				Model: "m", Messages: []core.Message{core.User("x")},
				MaxOutputTokens: new(256), Temperature: new(0.2), TopP: new(0.9),
				CacheKey: "k1", ServiceTier: "flex", User: "u1", Metadata: map[string]string{"b": "2", "a": "1"},
			},
		},
		{
			name: "structured_output",
			req: &core.Request{
				Model: "m", Messages: []core.Message{core.User("x")},
				ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONSchema, Schema: schema(), Strict: true},
			},
		},
		{
			name: "json_object_and_text",
			req: &core.Request{
				Model: "m", Messages: []core.Message{core.User("x")},
				ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONObject},
			},
		},
		{
			name: "reasoning_stateless",
			req: &core.Request{
				Model: "m", Messages: []core.Message{core.User("think")},
				Reasoning: &core.ReasoningConfig{Effort: core.EffortHigh, Summary: true},
			},
		},
		{
			name: "reasoning_budget_stateful",
			opts: []openairesponses.Option{openairesponses.WithStateless(false)},
			req: &core.Request{
				Model: "m", Messages: []core.Message{core.User("think")},
				Reasoning: &core.ReasoningConfig{BudgetTokens: new(4000), Adaptive: true},
			},
			losses: []string{"reasoning.budget_tokens", "reasoning.adaptive"},
		},
		{
			name: "reasoning_disabled",
			req: &core.Request{
				Model: "m", Messages: []core.Message{core.User("x")},
				Reasoning: &core.ReasoningConfig{Enabled: new(false)},
			},
		},
		{
			name: "media",
			req: &core.Request{
				Model: "m",
				Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{
					core.Text("Compare"),
					core.Image("image/png", []byte("png!")),
					core.ImageURL("https://example.com/a.png"),
					{Kind: core.PartImage, Media: &core.Media{FileID: "file_1"}},
					core.Document("application/pdf", []byte("%PDF"), "report.pdf"),
					{Kind: core.PartDocument, Media: &core.Media{URL: "https://example.com/r.pdf"}},
					{Kind: core.PartDocument, Media: &core.Media{FileID: "file_2"}},
				}}},
			},
		},
		{
			name: "history_with_tools_and_state",
			req: &core.Request{
				Model: "m",
				Messages: []core.Message{
					core.User("Weather in Paris?"),
					{Role: core.RoleAssistant, Parts: []core.Part{
						{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: "display only", Summary: true}},
						{Kind: core.PartSealed, Sealed: &core.Sealed{Family: openairesponses.Family, Type: "reasoning", Data: `{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc=="}`}},
						{Kind: core.PartSealed, Sealed: &core.Sealed{Family: "anthropic", Type: "signature", Data: "sig"}},
						core.Text("Let me check."),
						call,
						core.ToolCallPart("call_2", "ping", nil),
						{Kind: core.PartRefusal, Text: "partial refusal"},
					}},
					{Role: core.RoleTool, Parts: []core.Part{
						core.ToolResultText("call_1", "18C, sunny", false),
						{Kind: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_2", Content: []core.Part{core.Text("pong"), core.Image("image/png", []byte("i"))}}},
					}},
					core.User("Thanks."),
				},
			},
			losses: []string{"sealed"},
			opts:   nil,
		},
		{
			name: "stateless_empty_reasoning_config_replay",
			req: &core.Request{
				Model: "m",
				Messages: []core.Message{
					core.User("Weather?"),
					{Role: core.RoleAssistant, Parts: []core.Part{
						{Kind: core.PartSealed, Sealed: &core.Sealed{Family: openairesponses.Family, Type: "reasoning", Data: `{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc=="}`}},
						call,
					}},
					{Role: core.RoleTool, Parts: []core.Part{core.ToolResultText("call_1", "18C", false)}},
				},
				Reasoning: &core.ReasoningConfig{},
			},
		},
		{
			name: "only_reasoning_parts_empty_input",
			req: &core.Request{
				Model: "m",
				Messages: []core.Message{{Role: core.RoleAssistant, Parts: []core.Part{
					{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: "x"}},
				}}},
			},
		},
		{
			name: "extra_overrides",
			req: &core.Request{
				Model: "m", Messages: []core.Message{core.User("x")}, MaxOutputTokens: new(10),
				Extra: map[string]json.RawMessage{
					"max_output_tokens":    json.RawMessage("99"),
					"previous_response_id": json.RawMessage(`"resp_0"`),
					"truncation":           json.RawMessage(`"auto"`),
					"text":                 json.RawMessage(`{"verbosity":"low"}`),
				},
			},
		},
		{
			name: "dropped_features",
			req: &core.Request{
				Model: "m", Messages: []core.Message{core.User("x")}, TopK: new(5), Seed: new(int64(1)),
				System: []core.Part{core.Image("image/png", nil)},
			},
			losses: []string{"system.image", "top_k", "seed"},
		},
	}
}

func TestGoldenRequestBodies(t *testing.T) {
	t.Parallel()
	for _, tt := range goldenCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"status":"completed","output":[]}`))
			})
			resp, err := newProvider(srv, tt.opts...).Generate(t.Context(), tt.req)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, l := range resp.Losses {
				got = append(got, l.Feature)
			}
			if len(got) != len(tt.losses) {
				t.Errorf("losses = %v, want %v", got, tt.losses)
			}
			for i := range min(len(got), len(tt.losses)) {
				if got[i] != tt.losses[i] {
					t.Errorf("loss %d = %q, want %q", i, got[i], tt.losses[i])
				}
			}
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, srv.bodies[0], "", "  "); err != nil {
				t.Fatal(err)
			}
			pretty.WriteByte('\n')
			path := filepath.Join("testdata", "golden", tt.name+".json")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil { //nolint:gosec // test fixture
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run go test -update)", err)
			}
			if !bytes.Equal(pretty.Bytes(), want) {
				t.Errorf("request body differs from %s (run go test -update to accept):\n%s", path, pretty.Bytes())
			}
		})
	}
}

func TestStatelessRejectsReasoningWithoutEncryptedContent(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"completed","output":[]}`))
	})
	req := &core.Request{Model: "m", Messages: []core.Message{
		core.User("go"),
		{Role: core.RoleAssistant, Parts: []core.Part{
			{Kind: core.PartSealed, Sealed: &core.Sealed{Family: openairesponses.Family, Type: "reasoning", Data: `{"id":"rs_1","type":"reasoning","summary":[]}`}},
			core.ToolCallPart("call_1", "f", nil),
		}},
	}}
	if _, err := newProvider(srv).Generate(t.Context(), req); err == nil {
		t.Fatal("want a rejection for an unreplayable reasoning item")
	}
	if len(srv.bodies) != 0 {
		t.Errorf("request was sent despite the rejection")
	}
}

func TestStreamBodySetsStream(t *testing.T) {
	t.Parallel()
	body := fixture(t, "stream_incomplete.sse")
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) { rawSSE(w, body) })
	if _, err := drain(t, newProvider(srv), request("x")); err != nil {
		t.Fatal(err)
	}
	b := srv.body(t, 0)
	if b["stream"] != true || b["store"] != false {
		t.Errorf("body = %v, want stream true and store false", b)
	}
	if h := srv.heads[0]; h.Get("Accept") != "text/event-stream" || h.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", h)
	}
}

func TestStatefulSendsNoStoreFlag(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"completed","output":[]}`))
	})
	if _, err := newProvider(srv, openairesponses.WithStateless(false)).Generate(t.Context(), request("x")); err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.body(t, 0)["store"]; ok {
		t.Error("stateful mode must leave store to the server")
	}
}

// A reply replayed as history reproduces the items the server sent.
func TestReasoningRoundTrip(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(fixture(t, "response_reasoning_tools.json")))
	})
	p := newProvider(srv)
	req := &core.Request{Model: "m", Messages: []core.Message{core.User("go")}, Reasoning: &core.ReasoningConfig{Effort: core.EffortLow}}
	resp, err := p.Generate(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.Messages = append(req.Messages, resp.Message(), core.Message{Role: core.RoleTool, Parts: []core.Part{
		core.ToolResultText("call_1", "sunny", false), core.ToolResultText("call_2", "noon", false),
	}})
	if _, err := p.Generate(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	items, _ := srv.body(t, 1)["input"].([]any)
	var types []string
	for _, it := range items {
		m, _ := it.(map[string]any)
		typ, _ := m["type"].(string)
		types = append(types, typ)
		if m["type"] == "reasoning" && (m["encrypted_content"] != "enc_abc==" || m["id"] != "rs_1") {
			t.Errorf("reasoning item = %v, want it replayed unchanged", m)
		}
	}
	want := []string{"message", "reasoning", "message", "function_call", "function_call", "function_call_output", "function_call_output"}
	if len(types) != len(want) {
		t.Fatalf("item types = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Errorf("item %d = %q, want %q", i, types[i], want[i])
		}
	}
}
