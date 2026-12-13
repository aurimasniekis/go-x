package gemini_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/gemini"
)

func TestStreamEvents(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		fixture string
		want    []string
		stop    core.StopReason
	}{
		{"thinking then answer with signature", "stream_thinking_text.sse", []string{
			"start gemini-2.5-flash",
			"part_start 0 reasoning", `delta 0 "Let me think"`, "usage",
			`delta 0 " about it."`, "usage",
			"part_stop 0", "part_start 1 text", `delta 1 "The answer"`, "usage",
			`delta 1 " is 4."`, "part_stop 1", "part_start 2 sealed thought_signature=c2lnbmF0dXJl", "part_stop 2", "usage",
			"stop end_turn",
		}, core.StopEndTurn},
		{"parallel calls get synthetic IDs", "stream_function_calls.sse", []string{
			"start gemini-2.5-flash",
			"part_start 0 tool_call get_weather gemini_call_1_get_weather", `delta 0 "{\"city\":\"Paris\"}"`, "part_stop 0",
			"part_start 1 sealed thought_signature=Y2FsbC1zaWc=", "part_stop 1",
			"part_start 2 tool_call get_time gemini_call_2_get_time", `delta 2 "{\"zone\":\"CET\"}"`, "part_stop 2",
			"stop tool_use",
		}, core.StopToolUse},
		{"text then call with an ID", "stream_text_then_call.sse", []string{
			"start gemini-2.5-flash",
			"part_start 0 text", `delta 0 "Checking "`, `delta 0 "now."`, "part_stop 0",
			"part_start 1 tool_call lookup abc123", `delta 1 "{}"`, "part_stop 1",
			"stop tool_use",
		}, core.StopToolUse},
		{"safety stop", "stream_safety_stop.sse", []string{
			"start gemini-2.5-flash", "part_start 0 text", `delta 0 "I will not"`, "usage", "part_stop 0", "stop content_filter",
		}, core.StopContentFilter},
		{"unknown parts are kept", "stream_unknown_part.sse", []string{
			"start gemini-2.5-flash", "unknown", "unknown", "part_start 0 text", `delta 0 "Done."`, "part_stop 0", "stop end_turn",
		}, core.StopEndTurn},
		{"signed unknown part keeps its payload", "stream_signed_inline_data.sse", []string{
			"start gemini-2.5-flash", "unknown", "part_start 0 sealed thought_signature=SIG", "part_stop 0", "unknown", "stop end_turn",
		}, core.StopEndTurn},
		{"max tokens with an empty last chunk", "stream_max_tokens.sse", []string{
			"start gemini-2.5-flash", "part_start 0 text", `delta 0 "long"`, "part_stop 0", "stop max_tokens",
		}, core.StopMaxTokens},
		{"signature in an empty trailing part", "stream_signature_only_tail.sse", []string{
			"start gemini-2.5-flash", "part_start 0 text", `delta 0 "Hello"`, "part_stop 0",
			"part_start 1 sealed thought_signature=dGFpbA==", "part_stop 1", "stop end_turn",
		}, core.StopEndTurn},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, reply("", fixture(t, tc.fixture)))
			events, err := streamAll(t, a.client(t), simpleRequest())
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			if got := describe(events); !slices.Equal(got, tc.want) {
				t.Errorf("events:\n got  %q\n want %q", got, tc.want)
			}
			if err := coretest.ValidateEvents(events); err != nil {
				t.Errorf("event order: %v", err)
			}
			resp, err := core.Collect(func(yield func(core.Event, error) bool) {
				for _, ev := range events {
					if !yield(ev, nil) {
						return
					}
				}
			})
			if err != nil || resp.Stop != tc.stop {
				t.Errorf("Collect = stop %q, err %v; want stop %q", resp.Stop, err, tc.stop)
			}
		})
	}
}

func TestStreamThinkingResponse(t *testing.T) {
	t.Parallel()
	a := newAPI(t, reply("", fixture(t, "stream_thinking_text.sse")))
	resp, err := core.Collect(a.client(t).Stream(t.Context(), simpleRequest()))
	if err != nil {
		t.Fatal(err)
	}
	if resp.ID != "resp-1" || resp.Model != "gemini-2.5-flash" {
		t.Errorf("ID, Model = %q, %q", resp.ID, resp.Model)
	}
	if len(resp.Parts) != 3 {
		t.Fatalf("%d parts, want reasoning, text and sealed", len(resp.Parts))
	}
	if r := resp.Parts[0]; r.Kind != core.PartReasoning || r.Reasoning.Text != "Let me think about it." || !r.Reasoning.Summary {
		t.Errorf("reasoning part = %+v", r)
	}
	if got := resp.Text(); got != "The answer is 4." {
		t.Errorf("text = %q", got)
	}
	if s := resp.Parts[2].Sealed; s == nil || s.Family != gemini.Family || s.Type != gemini.SealedThoughtSignature || s.Data != "c2lnbmF0dXJl" {
		t.Errorf("sealed part = %+v", resp.Parts[2])
	}
	u := resp.Usage
	if *u.Input != 10 || *u.Output != 6 || *u.CacheRead != 4 || *u.Reasoning != 20 || u.CacheWrite != nil {
		t.Errorf("usage = in %d out %d cache %d reasoning %d write %v", *u.Input, *u.Output, *u.CacheRead, *u.Reasoning, u.CacheWrite)
	}
	if !u.InputIncludesCache || u.OutputIncludesReasoning {
		t.Errorf("usage flags = %v, %v; Gemini counts cache inside input and thoughts outside output", u.InputIncludesCache, u.OutputIncludesReasoning)
	}
	if got := *u.UncachedInput(); got != 6 {
		t.Errorf("UncachedInput = %d, want 6", got)
	}
	// Cost must add the thinking tokens to the output.
	cost, err := core.Pricing{Currency: "USD", Input: "1", Output: "10"}.Cost(u)
	if err != nil || cost.Amount != (10*1+26*10)*10_000 {
		t.Errorf("cost = %+v, %v; want 10 input and 26 output tokens priced", cost, err)
	}
}

func TestStreamFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		fixture    string
		wantKind   core.ErrorKind
		wantEvents int
		executed   bool
	}{
		{"blocked prompt", "stream_blocked_prompt.sse", core.ErrorKindContentFilter, 0, false},
		{"error inside the stream", "stream_in_band_error.sse", core.ErrorKindOverloaded, 3, true},
		{"truncated stream", "stream_truncated.sse", core.ErrorKindProtocol, 3, true},
		{"malformed chunk", "stream_malformed.sse", core.ErrorKindProtocol, 0, true},
		{"no data at all", "stream_empty.sse", core.ErrorKindProtocol, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, reply("", fixture(t, tc.fixture)))
			events, err := streamAll(t, a.client(t), simpleRequest())
			var ce *core.Error
			if !errors.As(err, &ce) {
				t.Fatalf("error = %v, want a *core.Error", err)
			}
			if ce.Kind != tc.wantKind || ce.Executed != tc.executed || ce.Provider != "gemini" {
				t.Errorf("error = kind %q executed %v provider %q, want kind %q executed %v", ce.Kind, ce.Executed, ce.Provider, tc.wantKind, tc.executed)
			}
			if len(events) != tc.wantEvents {
				t.Errorf("%d events before the error, want %d: %q", len(events), tc.wantEvents, describe(events))
			}
		})
	}
}

func TestStreamEventTooLarge(t *testing.T) {
	t.Parallel()
	a := newAPI(t, reply("", fixture(t, "stream_thinking_text.sse")))
	_, err := streamAll(t, a.client(t, gemini.WithMaxEventSize(64)), simpleRequest())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindProtocol || !ce.Executed {
		t.Errorf("error = %v, want an ambiguous protocol error", err)
	}
}

func TestStreamKeepsRawChunks(t *testing.T) {
	t.Parallel()
	a := newAPI(t, reply("", fixture(t, "stream_function_calls.sse")))
	events, err := streamAll(t, a.client(t), simpleRequest())
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		ResponseID string `json:"responseId"`
	}
	if err := json.Unmarshal(events[0].Raw, &raw); err != nil || raw.ResponseID != "resp-1" {
		t.Errorf("start event Raw = %s (%v), want the first chunk", events[0].Raw, err)
	}
}

func TestGenerate(t *testing.T) {
	t.Parallel()
	const body = `{"candidates":[{"content":{"role":"model","parts":[
		{"text":"Plan","thought":true},{"text":"Hello"},{"text":" there","thoughtSignature":"c2ln"},
		{"functionCall":{"name":"lookup","args":{"q":"x"}}}],"role":"model"},"finishReason":"STOP",
		"safetyRatings":[{"category":"HARM_CATEGORY_HARASSMENT","probability":"NEGLIGIBLE"}]}],
		"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3,"toolUsePromptTokenCount":2},
		"modelVersion":"gemini-2.5-pro-001","responseId":"r-9"}`
	a := newAPI(t, reply(body, ""))
	resp, err := a.client(t).Generate(t.Context(), simpleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if resp.ID != "r-9" || resp.Model != "gemini-2.5-pro-001" || resp.Stop != core.StopToolUse {
		t.Errorf("response = %q %q %q", resp.ID, resp.Model, resp.Stop)
	}
	if resp.Text() != "Hello there" || len(resp.ToolCalls()) != 1 || resp.ToolCalls()[0].ID != "gemini_call_1_lookup" {
		t.Errorf("text %q, calls %+v", resp.Text(), resp.ToolCalls())
	}
	if got := *resp.Usage.Input; got != 9 || resp.Usage.Output == nil || resp.Usage.Reasoning != nil || resp.Usage.CacheRead != nil {
		t.Errorf("usage = %+v, want input 9 (prompt plus tool-use prompt) and nothing invented", resp.Usage)
	}
	var kept struct {
		Candidates []struct {
			SafetyRatings []json.RawMessage `json:"safetyRatings"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(resp.Raw, &kept); err != nil || len(kept.Candidates) != 1 || len(kept.Candidates[0].SafetyRatings) != 1 {
		t.Errorf("Raw = %s (%v), want the whole body including safety ratings", resp.Raw, err)
	}
	// The assistant message can be sent back as is.
	msg := resp.Message()
	if msg.Role != core.RoleAssistant || len(msg.Parts) != 4 {
		t.Errorf("Message = %+v", msg)
	}
}

func TestGenerateFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body string
		wantKind   core.ErrorKind
	}{
		{"blocked prompt", `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"}}`, core.ErrorKindContentFilter},
		{"not JSON", `<html>`, core.ErrorKindProtocol},
		{"no finish reason", `{"candidates":[{"content":{"parts":[{"text":"x"}]}}]}`, core.ErrorKindProtocol},
		{"error in a 200", `{"error":{"code":500,"message":"boom","status":"INTERNAL"}}`, core.ErrorKindUpstream},
		{"bad part", `{"candidates":[{"content":{"parts":["x"]}}]}`, core.ErrorKindProtocol},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, reply(tc.body, ""))
			_, err := a.client(t).Generate(t.Context(), simpleRequest())
			if !errors.Is(err, tc.wantKind.Err()) {
				t.Errorf("error = %v, want kind %q", err, tc.wantKind)
			}
		})
	}
}

func TestStopReasons(t *testing.T) {
	t.Parallel()
	tests := map[string]core.StopReason{
		"STOP": core.StopEndTurn, "MAX_TOKENS": core.StopMaxTokens, "SAFETY": core.StopContentFilter,
		"RECITATION": core.StopContentFilter, "BLOCKLIST": core.StopContentFilter, "PROHIBITED_CONTENT": core.StopContentFilter,
		"SPII": core.StopContentFilter, "MALFORMED_FUNCTION_CALL": core.StopError, "OTHER": core.StopUnknown,
		"FINISH_REASON_UNSPECIFIED": core.StopUnknown, "SOMETHING_NEW": core.StopUnknown,
	}
	for reason, want := range tests {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			body := `{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"` + reason + `"}]}`
			a := newAPI(t, reply(body, ""))
			resp, err := a.client(t).Generate(t.Context(), simpleRequest())
			if err != nil || resp.Stop != want {
				t.Errorf("stop = %q, %v; want %q", resp.Stop, err, want)
			}
		})
	}
}
