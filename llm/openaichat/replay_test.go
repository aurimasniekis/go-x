package openaichat_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/openaichat"
)

func TestStreamFixtures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		file    string
		dialect openaichat.Dialect
		want    string
	}{
		{
			name: "parallel tool calls with interleaved arguments", file: "openai_parallel_tools.sse", dialect: openaichat.OpenAI(),
			want: `text:"Checking both cities. " call:call_a:get_weather:{"city":"Paris"} call:call_b:get_weather:{"city":"Rome"} stop=tool_use in=50 out=20 cr=30 cw=nil rs=4`,
		},
		{
			name: "reasoning content then text with cache hits", file: "deepseek_reasoning.sse", dialect: openaichat.DeepSeek(),
			want: `reasoning:"The user wants a greeting." text:"Hello!" stop=end_turn in=20 out=9 cr=8 cw=nil rs=5`,
		},
		{
			name: "comments, reasoning field, unknown delta keys and cache writes", file: "openrouter_comment_unknown.sse", dialect: openaichat.OpenRouter(),
			want: `reasoning:"Thinking" text:"Answer." stop=end_turn in=7 out=3 cr=0 cw=2 rs=nil`,
		},
		{
			name: "whole tool call without id or index, finish stop", file: "ollama_whole_tool_call.sse", dialect: openaichat.Ollama(),
			want: `call:call_0:get_weather:{"city":"Oslo"} stop=tool_use in=nil out=nil cr=nil cw=nil rs=nil`,
		},
		{
			name: "refusal", file: "refusal.sse", dialect: openaichat.OpenAI(),
			want: `refusal:"I cannot help with that." stop=refusal in=nil out=nil cr=nil cw=nil rs=nil`,
		},
		{
			name: "length", file: "length.sse", dialect: openaichat.OpenAI(),
			want: `text:"Cut off" stop=max_tokens in=nil out=nil cr=nil cw=nil rs=nil`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newClient(t, tt.dialect, serveFixture(t, "stream/"+tt.file, "text/event-stream"))
			var events []core.Event
			for ev, err := range c.Stream(t.Context(), simpleRequest()) {
				if err != nil {
					t.Fatalf("Stream: %v", err)
				}
				events = append(events, ev)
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
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if got := summarize(resp); got != tt.want {
				t.Errorf("stream = %s\nwant     %s", got, tt.want)
			}
		})
	}
}

func TestStreamKeepsRawAndUnknown(t *testing.T) {
	t.Parallel()
	c := newClient(t, openaichat.OpenRouter(), serveFixture(t, "stream/openrouter_comment_unknown.sse", "text/event-stream"))
	var unknown, raw int
	var first core.Event
	for ev, err := range c.Stream(t.Context(), simpleRequest()) {
		if err != nil {
			t.Fatal(err)
		}
		if first.Kind == "" {
			first = ev
		}
		if ev.Kind == core.EventUnknown {
			unknown++
			if !strings.Contains(string(ev.Raw), "url_citation") && !strings.Contains(string(ev.Raw), "reasoning_details") {
				t.Errorf("unknown event Raw = %s, want the chunk", ev.Raw)
			}
		}
		if len(ev.Raw) > 0 {
			raw++
		}
	}
	if unknown != 2 {
		t.Errorf("unknown events = %d, want 2 (the reasoning_details and annotations chunks)", unknown)
	}
	if first.Kind != core.EventStart || first.ResponseID != "chatcmpl-abc" || first.Model != "gpt-example" {
		t.Errorf("first event = %+v, want a start with the response ID and model", first)
	}
	if raw < 5 {
		t.Errorf("%d events carry Raw, want at least one per chunk", raw)
	}
}

func TestStreamFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		file     string
		wantKind core.ErrorKind
		events   int // events delivered before the error
	}{
		{name: "truncated stream", file: "truncated.sse", wantKind: core.ErrorKindProtocol, events: 4},
		{name: "in-band upstream error after output", file: "in_band_error.sse", wantKind: core.ErrorKindUpstream, events: 3},
		{name: "in-band rate limit", file: "in_band_rate_limit.sse", wantKind: core.ErrorKindRateLimited},
		{name: "invalid JSON chunk", file: "bad_json.sse", wantKind: core.ErrorKindProtocol},
		{name: "tool fragment without a start", file: "orphan_tool_fragment.sse", wantKind: core.ErrorKindProtocol, events: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newClient(t, openaichat.OpenAI(), serveFixture(t, "stream/"+tt.file, "text/event-stream"))
			n := 0
			var got error
			for _, err := range c.Stream(t.Context(), simpleRequest()) {
				if err != nil {
					got = err
					break
				}
				n++
			}
			var ce *core.Error
			if !errors.As(got, &ce) {
				t.Fatalf("error = %v, want *core.Error", got)
			}
			if ce.Kind != tt.wantKind {
				t.Errorf("kind = %q, want %q", ce.Kind, tt.wantKind)
			}
			if !ce.Executed {
				t.Error("Executed is false for a failure after the server accepted the request")
			}
			if n != tt.events {
				t.Errorf("%d events before the error, want %d", n, tt.events)
			}
		})
	}
}

func TestGenerateFixtures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		file    string
		dialect openaichat.Dialect
		want    string
	}{
		{
			name: "usage details", file: "openai_basic.json", dialect: openaichat.OpenAI(),
			want: `text:"Hello there." stop=end_turn in=12 out=4 cr=3 cw=nil rs=1`,
		},
		{
			name: "reasoning content and cache hits", file: "deepseek_reasoning.json", dialect: openaichat.DeepSeek(),
			want: `reasoning:"Compute it." text:"42" stop=end_turn in=10 out=6 cr=4 cw=nil rs=nil`,
		},
		{
			name: "tool calls, one without an ID", file: "tool_calls.json", dialect: openaichat.OpenAI(),
			want: `call:call_one:get_weather:{"city":"Paris"} call:call_1:get_time:{} stop=tool_use in=nil out=nil cr=nil cw=nil rs=nil`,
		},
		{
			name: "finish stop with tool calls is tool use", file: "ollama_stop_with_tool.json", dialect: openaichat.Ollama(),
			want: `reasoning:"hm" call:call_9:get_weather:{"city":"Oslo"} stop=tool_use in=nil out=nil cr=nil cw=nil rs=nil`,
		},
		{
			name: "refusal", file: "refusal.json", dialect: openaichat.OpenAI(),
			want: `refusal:"No." stop=refusal in=nil out=nil cr=nil cw=nil rs=nil`,
		},
		{
			name: "array content and length", file: "length_array_content.json", dialect: openaichat.OpenAI(),
			want: `text:"Half done" stop=max_tokens in=nil out=nil cr=nil cw=nil rs=nil`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newClient(t, tt.dialect, serveFixture(t, "response/"+tt.file, "application/json"))
			resp, err := c.Generate(t.Context(), simpleRequest())
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if got := summarize(resp); got != tt.want {
				t.Errorf("response = %s\nwant       %s", got, tt.want)
			}
			if !strings.Contains(string(resp.Raw), "chatcmpl-xyz") {
				t.Errorf("Raw = %s, want the response body", resp.Raw)
			}
		})
	}
}

func TestGenerateBodyErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		file string
		kind core.ErrorKind
	}{
		{name: "error inside a 200 body", file: "error_in_200.json", kind: core.ErrorKindRateLimited},
		{name: "no choices", file: "no_choices.json", kind: core.ErrorKindProtocol},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newClient(t, openaichat.OpenAI(), serveFixture(t, "response/"+tt.file, "application/json"))
			_, err := c.Generate(t.Context(), simpleRequest())
			if !errors.Is(err, tt.kind.Err()) {
				t.Errorf("error = %v, want kind %q", err, tt.kind)
			}
		})
	}
}

func TestStreamJSONBodyInsteadOfStream(t *testing.T) {
	t.Parallel()
	c := newClient(t, openaichat.OpenAI(), serveFixture(t, "response/error_in_200.json", "application/json"))
	_, err := core.Collect(c.Stream(t.Context(), simpleRequest()))
	if !errors.Is(err, core.ErrRateLimited) {
		t.Errorf("error = %v, want a rate limit error from the JSON body", err)
	}
	c = newClient(t, openaichat.OpenAI(), serveFixture(t, "response/openai_basic.json", "application/json"))
	_, err = core.Collect(c.Stream(t.Context(), simpleRequest()))
	if !errors.Is(err, core.ErrProtocol) {
		t.Errorf("error = %v, want a protocol error for a non-stream reply", err)
	}
}
