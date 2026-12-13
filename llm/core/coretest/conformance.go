package coretest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
)

// Failure describes an HTTP failure the upstream should produce.
type Failure struct {
	// Kind is the error kind the adapter is expected to report.
	Kind core.ErrorKind
	// Status is the HTTP status the fake server answers with.
	Status int
	// Message is the human-readable message in the error body. The
	// conformance suite sets it to text containing the API key, to check
	// that adapters scrub it.
	Message string
	// RetryAfter is sent as a Retry-After header (whole seconds) and
	// expected back in [core.Error.RetryAfter]; zero sends none.
	RetryAfter time.Duration
}

// Scenario describes, in protocol-neutral terms, what the fake upstream
// server of an adapter test should do for one conformance case. The
// adapter's [Factory] turns it into wire-format responses (JSON or SSE) from
// an httptest server and returns a provider pointed at that server.
type Scenario struct {
	// Name names the case.
	Name string
	// APIKey is the credential the provider must be configured with.
	APIKey string
	// Text is the text the upstream replies with. Streaming replies
	// should split it into at least two chunks.
	Text string
	// ToolCall, when set, is the tool call the upstream makes instead of
	// text; Stop is then [core.StopToolUse].
	ToolCall *core.ToolCall
	// Usage is the usage the upstream reports; nil means it reports none.
	Usage *core.Usage
	// Stop is the stop reason the adapter is expected to report.
	Stop core.StopReason
	// Fail, when set, makes the upstream fail with this error (before
	// any output).
	Fail *Failure
	// Stall makes the upstream send the start of a streaming reply (the
	// text "partial") and then keep the connection open, sending
	// nothing, until the client disconnects.
	Stall bool
}

// Factory builds the provider under test for a scenario. It starts any
// fake server it needs and registers its shutdown with t.Cleanup.
type Factory func(t *testing.T, s Scenario) core.Provider

// FakeFactory is a [Factory] that returns [FakeFor] the scenario. It is the
// reference behavior adapters are held to.
func FakeFactory(_ *testing.T, s Scenario) core.Provider { return FakeFor(s) }

// FakeFor returns a [Fake] that behaves as scenario s says, for any
// number of calls.
func FakeFor(s Scenario) *Fake {
	f := &Fake{repeat: true}
	f.Push(stepFor(s, f.Name()))
	return f
}

func stepFor(s Scenario, provider string) Step {
	if s.Fail != nil {
		return Step{Err: &core.Error{
			Kind: s.Fail.Kind, Provider: provider, Status: s.Fail.Status,
			Message: core.Scrub(s.Fail.Message, s.APIKey), RetryAfter: s.Fail.RetryAfter,
		}}
	}
	resp := &core.Response{ID: "resp_1", Model: "test-model", Stop: s.Stop}
	if s.Usage != nil {
		resp.Usage = *s.Usage
	}
	switch {
	case s.Stall:
		resp.Parts = []core.Part{core.Text("partial")}
		evs := EventsOf(resp)
		return Step{Events: evs[:len(evs)-1], Hold: true}
	case s.ToolCall != nil:
		resp.Parts = []core.Part{{Kind: core.PartToolCall, ToolCall: s.ToolCall}}
	default:
		resp.Parts = []core.Part{core.Text(s.Text)}
	}
	return Step{Response: resp}
}

func conformanceRequest(withTool bool) *core.Request {
	req := &core.Request{Model: "test-model", Messages: []core.Message{core.User("Say hello.")}}
	if withTool {
		req.Tools = []core.Tool{{
			Name: "get_weather", Description: "Weather for a city.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
		}}
	}
	return req
}

// Conformance runs the behavioral suite every [core.Provider] must pass
// against the provider returned by newProvider. Call it from the adapter's
// own tests, with a Factory backed by an httptest server:
//
//	func TestConformance(t *testing.T) { coretest.Conformance(t, newTestProvider) }
//
// It checks, for both Generate and Stream: text replies, tool calls, usage
// that is reported and usage that is not (nil, not zero), every error kind
// with its Retry-After, that the API key never appears in an error, a
// well-formed event order, cancellation of a stalled stream, stopping a
// stream early, and request validation. Subtests run in parallel.
func Conformance(t *testing.T, newProvider Factory) {
	t.Helper()
	const key = "sk-conformance-secret-0123456789"
	run := func(name string, s Scenario, f func(t *testing.T, p core.Provider)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s.Name, s.APIKey = name, key
			f(t, newProvider(t, s))
		})
	}
	usage := &core.Usage{Input: core.Int64(12), Output: core.Int64(5), CacheRead: core.Int64(3)}

	run("text", Scenario{Text: "Hello, world!", Stop: core.StopEndTurn, Usage: usage}, func(t *testing.T, p core.Provider) {
		t.Helper()
		req := conformanceRequest(false)
		resp, err := p.Generate(t.Context(), req)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		checkText(t, "Generate", resp, "Hello, world!", core.StopEndTurn)
		checkUsage(t, "Generate", resp.Usage, usage)

		streamed, events := collectStream(t, p, req)
		if err := ValidateEvents(events); err != nil {
			t.Errorf("Stream events: %v", err)
		}
		checkText(t, "Stream", streamed, "Hello, world!", core.StopEndTurn)
		checkUsage(t, "Stream", streamed.Usage, usage)
	})

	run("usage_not_reported", Scenario{Text: "ok", Stop: core.StopEndTurn}, func(t *testing.T, p core.Provider) {
		t.Helper()
		req := conformanceRequest(false)
		resp, err := p.Generate(t.Context(), req)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if resp.Usage.Input != nil || resp.Usage.Output != nil {
			t.Errorf("Generate usage = %+v, want nil categories when the provider reports none", resp.Usage)
		}
		streamed, _ := collectStream(t, p, req)
		if streamed.Usage.Input != nil || streamed.Usage.Output != nil {
			t.Errorf("Stream usage = %+v, want nil categories when the provider reports none", streamed.Usage)
		}
	})

	call := &core.ToolCall{ID: "call_1", Name: "get_weather", Arguments: json.RawMessage(`{"city":"Paris"}`)}
	run("tool_call", Scenario{ToolCall: call, Stop: core.StopToolUse}, func(t *testing.T, p core.Provider) {
		t.Helper()
		req := conformanceRequest(true)
		resp, err := p.Generate(t.Context(), req)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		checkCall(t, "Generate", resp, call)
		streamed, events := collectStream(t, p, req)
		if err := ValidateEvents(events); err != nil {
			t.Errorf("Stream events: %v", err)
		}
		checkCall(t, "Stream", streamed, call)
	})

	failures := []Failure{
		{Kind: core.ErrorKindRateLimited, Status: 429, Message: "slow down", RetryAfter: 7 * time.Second},
		{Kind: core.ErrorKindAuthentication, Status: 401, Message: "bad key"},
		{Kind: core.ErrorKindOverloaded, Status: 529, Message: "overloaded"},
		{Kind: core.ErrorKindContextLength, Status: 400, Message: "prompt is too long"},
		{Kind: core.ErrorKindInvalidRequest, Status: 400, Message: "bad field"},
		{Kind: core.ErrorKindUpstream, Status: 500, Message: "internal error"},
	}
	for _, fl := range failures {
		run("error_"+string(fl.Kind), Scenario{Fail: &fl}, func(t *testing.T, p core.Provider) {
			t.Helper()
			req := conformanceRequest(false)
			_, err := p.Generate(t.Context(), req)
			checkFailure(t, "Generate", err, p, fl)
			events := 0
			var streamErr error
			for _, err := range p.Stream(t.Context(), req) {
				if err != nil {
					streamErr = err
					break
				}
				events++
			}
			if events != 0 {
				t.Errorf("Stream yielded %d events before a failure that precedes any output, want 0", events)
			}
			checkFailure(t, "Stream", streamErr, p, fl)
		})
	}

	leak := Failure{Kind: core.ErrorKindAuthentication, Status: 401, Message: "invalid key " + key + " rejected"}
	run("error_hides_api_key", Scenario{Fail: &leak}, func(t *testing.T, p core.Provider) {
		t.Helper()
		req := conformanceRequest(false)
		_, err := p.Generate(t.Context(), req)
		if err == nil || strings.Contains(err.Error(), key) {
			t.Errorf("Generate error = %v, want an error without the API key", err)
		}
		_, err = core.Collect(p.Stream(t.Context(), req))
		if err == nil || strings.Contains(err.Error(), key) {
			t.Errorf("Stream error = %v, want an error without the API key", err)
		}
	})

	run("cancel_mid_stream", Scenario{Stall: true}, func(t *testing.T, p core.Provider) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var last error
		got := 0
		for ev, err := range p.Stream(ctx, conformanceRequest(false)) {
			if err != nil {
				last = err
				break
			}
			got++
			if ev.Kind == core.EventDelta {
				cancel()
			}
		}
		if got == 0 {
			t.Fatalf("stream yielded no events before cancellation (error %v)", last)
		}
		if !errors.Is(last, core.ErrCanceled) && !errors.Is(last, context.Canceled) {
			t.Errorf("error after cancel = %v, want core.ErrCanceled", last)
		}
	})

	run("stop_early", Scenario{Stall: true}, func(t *testing.T, p core.Provider) {
		t.Helper()
		got := 0
		for _, err := range p.Stream(t.Context(), conformanceRequest(false)) {
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			got++
			break
		}
		if got != 1 {
			t.Errorf("stream yielded %d events before the early stop, want 1", got)
		}
	})

	run("invalid_request", Scenario{Text: "unused", Stop: core.StopEndTurn}, func(t *testing.T, p core.Provider) {
		t.Helper()
		bad := &core.Request{Messages: []core.Message{core.User("no model")}}
		if _, err := p.Generate(t.Context(), bad); !errors.Is(err, core.ErrInvalidRequest) {
			t.Errorf("Generate(no model) error = %v, want core.ErrInvalidRequest", err)
		}
		if _, err := core.Collect(p.Stream(t.Context(), bad)); !errors.Is(err, core.ErrInvalidRequest) {
			t.Errorf("Stream(no model) error = %v, want core.ErrInvalidRequest", err)
		}
	})
}

func collectStream(t *testing.T, p core.Provider, req *core.Request) (*core.Response, []core.Event) {
	t.Helper()
	var events []core.Event
	for ev, err := range p.Stream(t.Context(), req) {
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		events = append(events, ev)
	}
	resp, err := core.Collect(func(yield func(core.Event, error) bool) {
		for i := range events {
			if !yield(events[i], nil) {
				return
			}
		}
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return resp, events
}

func checkText(t *testing.T, label string, resp *core.Response, text string, stop core.StopReason) {
	t.Helper()
	if got := resp.Text(); got != text {
		t.Errorf("%s text = %q, want %q", label, got, text)
	}
	if resp.Stop != stop {
		t.Errorf("%s stop = %q, want %q", label, resp.Stop, stop)
	}
}

func checkUsage(t *testing.T, label string, got core.Usage, want *core.Usage) {
	t.Helper()
	pairs := []struct {
		name      string
		got, want *int64
	}{
		{"input", got.Input, want.Input},
		{"output", got.Output, want.Output},
		{"cache_read", got.CacheRead, want.CacheRead},
		{"cache_write", got.CacheWrite, want.CacheWrite},
		{"reasoning", got.Reasoning, want.Reasoning},
	}
	for _, p := range pairs {
		if !reflect.DeepEqual(p.got, p.want) {
			t.Errorf("%s usage %s = %s, want %s", label, p.name, fmtPtr(p.got), fmtPtr(p.want))
		}
	}
}

func fmtPtr(p *int64) string {
	if p == nil {
		return "unreported"
	}
	b, _ := json.Marshal(*p) //nolint:errchkjson // marshaling an int64 cannot fail
	return string(b)
}

func checkCall(t *testing.T, label string, resp *core.Response, want *core.ToolCall) {
	t.Helper()
	calls := resp.ToolCalls()
	if len(calls) != 1 {
		t.Fatalf("%s: %d tool calls, want 1", label, len(calls))
	}
	if calls[0].Name != want.Name {
		t.Errorf("%s tool name = %q, want %q", label, calls[0].Name, want.Name)
	}
	var gotArgs, wantArgs any
	if err := calls[0].Decode(&gotArgs); err != nil {
		t.Errorf("%s arguments: %v", label, err)
	}
	_ = json.Unmarshal(want.Arguments, &wantArgs)
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Errorf("%s arguments = %v, want %v", label, gotArgs, wantArgs)
	}
	if calls[0].ID == "" {
		t.Errorf("%s tool call has no ID", label)
	}
	if resp.Stop != core.StopToolUse {
		t.Errorf("%s stop = %q, want %q", label, resp.Stop, core.StopToolUse)
	}
}

func checkFailure(t *testing.T, label string, err error, p core.Provider, want Failure) {
	t.Helper()
	var ce *core.Error
	if !errors.As(err, &ce) {
		t.Fatalf("%s error = %v, want a *core.Error", label, err)
	}
	if ce.Kind != want.Kind {
		t.Errorf("%s kind = %q, want %q", label, ce.Kind, want.Kind)
	}
	if ce.Status != want.Status {
		t.Errorf("%s status = %d, want %d", label, ce.Status, want.Status)
	}
	if ce.RetryAfter != want.RetryAfter {
		t.Errorf("%s RetryAfter = %v, want %v", label, ce.RetryAfter, want.RetryAfter)
	}
	if ce.Provider != p.Name() {
		t.Errorf("%s provider = %q, want %q", label, ce.Provider, p.Name())
	}
	if ce.Executed {
		t.Errorf("%s Executed is set for a failure the server answered", label)
	}
	if !errors.Is(err, want.Kind.Err()) {
		t.Errorf("%s error does not match the sentinel for %q", label, want.Kind)
	}
}
