package anthropic_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

var weatherTool = core.Tool{
	Name: "get_weather", Description: "Weather for a city.",
	Parameters: raw(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
}

func TestRequestBodies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		req        *core.Request
		wantLosses []string // features expected in Response.Losses
	}{
		{
			name: "basic",
			req: &core.Request{
				Model:           "claude-test",
				System:          []core.Part{core.Text("Be terse.")},
				Messages:        []core.Message{core.User("Hi"), core.Assistant("Hello."), core.User("Again")},
				MaxOutputTokens: new(512),
				Temperature:     new(0.5),
				TopP:            new(0.9),
				TopK:            new(40),
				Stop:            []string{"END"},
			},
		},
		{
			name: "default_max_tokens_and_system_message",
			req: &core.Request{
				Model: "claude-test",
				Messages: []core.Message{
					{Role: core.RoleSystem, Parts: []core.Part{core.Text("From a system message.")}},
					core.User("Hi"),
					{Role: core.RoleDeveloper, Parts: []core.Part{core.Text("Late instruction.")}},
				},
			},
			wantLosses: []string{"message.system"},
		},
		{
			name: "tools_and_results",
			req: &core.Request{
				Model: "claude-test",
				Messages: []core.Message{
					core.User("Weather in Paris and Rome?"),
					{Role: core.RoleAssistant, Parts: []core.Part{
						core.Text("Checking."),
						core.ToolCallPart("call.1", "get_weather", raw(`{"city":"Paris"}`)),
						core.ToolCallPart("call 2", "get_weather", nil),
					}},
					{Role: core.RoleTool, Parts: []core.Part{
						core.Text("Note first."),
						core.ToolResultText("call.1", "18C", false),
						core.ToolResultText("call 2", "boom", true),
					}},
					core.User("Thanks"),
				},
				Tools:             []core.Tool{weatherTool, {Kind: core.ToolBuiltin, Name: "web_search", Raw: raw(`{"type":"web_search_20260318","name":"web_search"}`)}},
				ToolChoice:        &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "get_weather"},
				ParallelToolCalls: new(false),
			},
			wantLosses: []string{"tool_call.id"},
		},
		{
			name: "thinking_replay",
			req: &core.Request{
				Model: "claude-test",
				Messages: []core.Message{
					core.User("Think."),
					{Role: core.RoleAssistant, Parts: []core.Part{
						{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: "hmm"}},
						{Kind: core.PartSealed, Sealed: &core.Sealed{Family: "anthropic", Type: "signature", Data: "sig=="}},
						{Kind: core.PartSealed, Sealed: &core.Sealed{Family: "anthropic", Type: "redacted_thinking", Data: "opaque"}},
						{Kind: core.PartSealed, Sealed: &core.Sealed{Family: "anthropic", Type: "server_tool_use", Data: `{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"x"}}`}},
						{Kind: core.PartSealed, Sealed: &core.Sealed{Family: "gemini", Type: "thought", Data: "zzz"}},
						{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: "unsigned"}},
						core.Text("Answer."),
					}},
					core.User("Go on"),
				},
			},
			wantLosses: []string{"sealed", "reasoning"},
		},
		{
			name: "cache_breakpoints",
			req: &core.Request{
				Model:  "claude-test",
				System: []core.Part{core.Text("s1").WithCache(core.CacheControl{TTL: 5 * time.Minute}), core.Text("s2").WithCache(core.CacheControl{TTL: time.Hour})},
				Messages: []core.Message{
					{Role: core.RoleUser, Parts: []core.Part{
						core.Text("a").WithCache(core.CacheControl{TTL: time.Hour}),
						core.Text("b").WithCache(core.CacheControl{}),
						core.Text("c").WithCache(core.CacheControl{TTL: 30 * time.Minute}),
						core.Text("d").WithCache(core.CacheControl{}),
					}},
				},
			},
			wantLosses: []string{"cache_control", "cache.ttl"},
		},
		{
			name: "media",
			req: &core.Request{
				Model: "claude-test",
				Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{
					core.Image("image/png", []byte("png-bytes")),
					core.ImageURL("https://example.com/cat.png"),
					core.Document("application/pdf", []byte("%PDF-1.7"), "Spec"),
					core.Document("text/plain", []byte("plain notes"), "Notes"),
					{Kind: core.PartDocument, Media: &core.Media{FileID: "file_123"}},
					core.Text("Describe them."),
				}}},
			},
		},
		{
			name: "reasoning_budget_drops_sampling",
			req: &core.Request{
				Model:           "claude-test",
				Messages:        []core.Message{core.User("Hi")},
				MaxOutputTokens: new(4096),
				Temperature:     new(0.2),
				TopK:            new(10),
				Seed:            new(int64(7)),
				Reasoning:       &core.ReasoningConfig{BudgetTokens: new(100), Summary: true},
			},
			wantLosses: []string{"reasoning.budget_tokens", "temperature", "top_k", "seed"},
		},
		{
			name: "reasoning_adaptive_drops_sampling",
			req: &core.Request{
				Model:       "claude-test",
				Messages:    []core.Message{core.User("Hi")},
				Temperature: new(0.2),
				TopK:        new(10),
				TopP:        new(0.9),
				Reasoning:   &core.ReasoningConfig{Effort: core.EffortHigh},
			},
			wantLosses: []string{"temperature", "top_k"},
		},
		{
			name: "reasoning_effort",
			req: &core.Request{
				Model:     "claude-test",
				Messages:  []core.Message{core.User("Hi")},
				Reasoning: &core.ReasoningConfig{Effort: core.EffortHigh, Summary: true},
			},
		},
		{
			name: "reasoning_disabled",
			req: &core.Request{
				Model:     "claude-test",
				Messages:  []core.Message{core.User("Hi")},
				Reasoning: &core.ReasoningConfig{Enabled: new(false)},
			},
		},
		{
			name: "structured_output_and_hints",
			req: &core.Request{
				Model:          "claude-test",
				Messages:       []core.Message{core.User("Extract.")},
				ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONSchema, Name: "p", Schema: raw(`{"type":"object","properties":{"n":{"type":"string"}}}`)},
				Reasoning:      &core.ReasoningConfig{Effort: core.EffortLow},
				User:           "user-1",
				Metadata:       map[string]string{"team": "x"},
				ServiceTier:    "standard_only",
				Extra:          map[string]json.RawMessage{"context_management": raw(`{"edits":[]}`), "max_tokens": raw("77")},
			},
			wantLosses: []string{"metadata"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			_, opts := serve(t, jsonReply(rec, okMessage))
			c := anthropic.New(opts...)
			resp, err := c.Generate(t.Context(), tc.req)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			body, _ := rec.last(t)
			golden(t, tc.name, body)
			var got []string
			for _, l := range resp.Losses {
				got = append(got, l.Feature)
			}
			seen := map[string]bool{}
			for _, f := range got {
				seen[f] = true
			}
			for _, want := range tc.wantLosses {
				if !seen[want] {
					t.Errorf("losses = %v, want one for %q", got, want)
				}
			}
			if len(tc.wantLosses) == 0 && len(got) != 0 {
				t.Errorf("unexpected losses %v", resp.Losses)
			}
		})
	}
}

func TestHeaders(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, opts := serve(t, jsonReply(rec, okMessage))
	opts = append(opts, anthropic.WithBeta("files-api-2025-04-14", "x-b"), anthropic.WithVersion("2024-01-01"),
		anthropic.WithHeader("X-Gateway", "g"), anthropic.WithHeader("x-api-key", "hijack"), anthropic.WithKeyFunc(func(context.Context) (string, error) { return "from-func", nil }))
	c := anthropic.New(opts...)
	if _, err := c.Generate(t.Context(), userReq("hi")); err != nil {
		t.Fatal(err)
	}
	_, h := rec.last(t)
	for k, want := range map[string]string{
		"X-Api-Key": "from-func", "Anthropic-Version": "2024-01-01", "Anthropic-Beta": "files-api-2025-04-14,x-b",
		"X-Gateway": "g", "Content-Type": "application/json", "Accept": "application/json",
	} {
		if got := h.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
}

func TestLossPolicy(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, opts := serve(t, jsonReply(rec, okMessage))
	c := anthropic.New(opts...)
	req := userReq("json please")
	req.ResponseFormat = &core.ResponseFormat{Kind: core.FormatJSONObject}

	_, err := c.Generate(t.Context(), req)
	var le *core.LossError
	if !errors.As(err, &le) || !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("Generate error = %v, want *core.LossError matching ErrUnsupported", err)
	}
	if len(rec.bodies) != 0 {
		t.Error("a request was sent despite the reject loss")
	}
	req.AllowLosses = true
	resp, err := c.Generate(t.Context(), req)
	if err != nil {
		t.Fatalf("Generate with AllowLosses: %v", err)
	}
	if len(resp.Losses) != 1 || resp.Losses[0].Severity != core.SeverityReject {
		t.Errorf("Losses = %+v, want the reject loss reported", resp.Losses)
	}
}

func TestInvalidRequests(t *testing.T) {
	t.Parallel()
	_, opts := serve(t, jsonReply(&recorder{}, okMessage))
	c := anthropic.New(opts...)
	cases := map[string]*core.Request{
		"builtin_without_raw": {Model: "m", Messages: []core.Message{core.User("x")}, Tools: []core.Tool{{Kind: core.ToolBuiltin, Name: "b"}}},
		"schema_missing":      {Model: "m", Messages: []core.Message{core.User("x")}, ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONSchema}},
		"negative_max_tokens": {Model: "m", Messages: []core.Message{core.User("x")}, MaxOutputTokens: new(-1)},
		"only_empty_text":     {Model: "m", Messages: []core.Message{core.User("")}},
		"unknown_role":        {Model: "m", Messages: []core.Message{{Role: "alien", Parts: []core.Part{core.Text("x")}}}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := c.Generate(t.Context(), req); !errors.Is(err, core.ErrInvalidRequest) {
				t.Errorf("error = %v, want invalid_request", err)
			}
		})
	}
}
