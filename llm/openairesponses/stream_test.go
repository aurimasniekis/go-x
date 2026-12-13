package openairesponses_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

func streamFixture(t *testing.T, name string, opts ...openairesponses.Option) (*openairesponses.Client, *recorder) {
	t.Helper()
	body := fixture(t, name)
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) { rawSSE(w, body) })
	return newProvider(srv, opts...), srv
}

func request(text string) *core.Request {
	return &core.Request{Model: "m", Messages: []core.Message{core.User(text)}}
}

func drain(t *testing.T, p core.Provider, req *core.Request) ([]core.Event, error) {
	t.Helper()
	var events []core.Event
	for ev, err := range p.Stream(t.Context(), req) {
		if err != nil {
			return events, err
		}
		events = append(events, ev)
	}
	return events, nil
}

func TestStreamReasoningAndParallelCalls(t *testing.T) {
	t.Parallel()
	p, _ := streamFixture(t, "stream_reasoning_tools.sse")
	events, err := drain(t, p, request("weather and time"))
	if err != nil {
		t.Fatal(err)
	}
	if err := coretest.ValidateEvents(events); err != nil {
		t.Fatal(err)
	}
	if events[0].Kind != core.EventStart || events[0].ResponseID != "resp_r1" || events[0].Model != "model-2026-01-01" {
		t.Errorf("first event = %+v, want start with the response ID and model", events[0])
	}
	resp, err := core.Collect(func(yield func(core.Event, error) bool) {
		for _, e := range events {
			if !yield(e, nil) {
				return
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != core.StopToolUse {
		t.Errorf("stop = %q, want tool_use", resp.Stop)
	}
	kinds := []core.PartKind{core.PartReasoning, core.PartSealed, core.PartToolCall, core.PartToolCall}
	if len(resp.Parts) != len(kinds) {
		t.Fatalf("got %d parts, want %d: %+v", len(resp.Parts), len(kinds), resp.Parts)
	}
	for i, k := range kinds {
		if resp.Parts[i].Kind != k {
			t.Errorf("part %d kind = %q, want %q", i, resp.Parts[i].Kind, k)
		}
	}
	if r := resp.Parts[0].Reasoning; r.Text != "Checking the weather." || !r.Summary {
		t.Errorf("reasoning = %+v, want the summary text", r)
	}
	s := resp.Parts[1].Sealed
	var item map[string]any
	if err := json.Unmarshal([]byte(s.Data), &item); err != nil {
		t.Fatalf("sealed data is not JSON: %v", err)
	}
	if s.Family != openairesponses.Family || s.Type != "reasoning" || item["encrypted_content"] != "enc_abc==" || item["id"] != "rs_1" {
		t.Errorf("sealed = %+v, want the whole reasoning item", s)
	}
	calls := resp.ToolCalls()
	if calls[0].ID != "call_1" || string(calls[0].Arguments) != `{"city":"Paris"}` || calls[1].ID != "call_2" || calls[1].Name != "get_time" {
		t.Errorf("calls = %+v", calls)
	}
	u := resp.Usage
	if *u.Input != 100 || *u.Output != 60 || *u.CacheRead != 40 || *u.Reasoning != 30 || u.CacheWrite != nil ||
		!u.InputIncludesCache || !u.OutputIncludesReasoning {
		t.Errorf("usage = %+v, want input 100 (incl. cache 40), output 60 (incl. reasoning 30)", u)
	}
	if un := u.UncachedInput(); *un != 60 {
		t.Errorf("uncached input = %d, want 60", *un)
	}
}

func TestStreamIncomplete(t *testing.T) {
	t.Parallel()
	p, _ := streamFixture(t, "stream_incomplete.sse")
	resp, err := core.Collect(p.Stream(t.Context(), request("story")))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() != "Once upon a" || resp.Stop != core.StopMaxTokens {
		t.Errorf("got %q stop %q, want the partial text and max_tokens", resp.Text(), resp.Stop)
	}
}

func TestStreamFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, file string
		kind       core.ErrorKind
		partial    string
	}{
		{"failed_response", "stream_failed.sse", core.ErrorKindUpstream, "Hel"},
		{"error_event", "stream_error_event.sse", core.ErrorKindRateLimited, ""},
		{"truncated", "stream_truncated.sse", core.ErrorKindProtocol, "cut o"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, _ := streamFixture(t, tt.file)
			resp, err := core.Collect(p.Stream(t.Context(), request("x")))
			var ce *core.Error
			if !errors.As(err, &ce) {
				t.Fatalf("error = %v, want *core.Error", err)
			}
			if ce.Kind != tt.kind || !ce.Executed || ce.Provider != "openai" {
				t.Errorf("error = %+v, want kind %q, Executed, provider openai", ce, tt.kind)
			}
			if resp.Text() != tt.partial {
				t.Errorf("partial text = %q, want %q", resp.Text(), tt.partial)
			}
			if ce.Retryable() {
				t.Error("a failure after the request started must not be Retryable")
			}
		})
	}
}

func TestStreamRefusal(t *testing.T) {
	t.Parallel()
	p, _ := streamFixture(t, "stream_refusal.sse")
	resp, err := core.Collect(p.Stream(t.Context(), request("x")))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Parts) != 1 || resp.Parts[0].Kind != core.PartRefusal || resp.Parts[0].Text != "I can't help with that." {
		t.Errorf("parts = %+v, want one refusal", resp.Parts)
	}
	if resp.Stop != core.StopRefusal {
		t.Errorf("stop = %q, want refusal", resp.Stop)
	}
}

func TestStreamHostedToolAndUnknownEvents(t *testing.T) {
	t.Parallel()
	p, _ := streamFixture(t, "stream_hosted_unknown.sse")
	events, err := drain(t, p, request("search"))
	if err != nil {
		t.Fatal(err)
	}
	if err := coretest.ValidateEvents(events); err != nil {
		t.Fatal(err)
	}
	unknown := 0
	for _, e := range events {
		if e.Kind == core.EventUnknown {
			unknown++
			if len(e.Raw) == 0 {
				t.Error("unknown event without Raw")
			}
		}
	}
	if unknown != 2 {
		t.Errorf("%d unknown events, want 2 (search progress and annotation)", unknown)
	}
	resp, _ := core.Collect(func(yield func(core.Event, error) bool) {
		for _, e := range events {
			if !yield(e, nil) {
				return
			}
		}
	})
	if resp.Text() != "Found it." || resp.Stop != core.StopEndTurn {
		t.Errorf("text %q stop %q, want the message from item.done alone", resp.Text(), resp.Stop)
	}
	if s := resp.Parts[0].Sealed; s == nil || s.Type != "web_search_call" || s.Family != openairesponses.Family {
		t.Errorf("first part = %+v, want the hosted tool call kept as sealed state", resp.Parts[0])
	}
}

func TestStreamOversizedEvent(t *testing.T) {
	t.Parallel()
	p, _ := streamFixture(t, "stream_incomplete.sse", openairesponses.WithMaxEventSize(64))
	_, err := core.Collect(p.Stream(t.Context(), request("x")))
	if !errors.Is(err, core.ErrProtocol) {
		t.Errorf("error = %v, want a protocol error for an oversized event", err)
	}
}

func TestStreamBadJSON(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) { rawSSE(w, "data: {not json\n\n") })
	_, err := core.Collect(newProvider(srv).Stream(t.Context(), request("x")))
	if !errors.Is(err, core.ErrProtocol) {
		t.Errorf("error = %v, want a protocol error", err)
	}
}

func TestStreamCarriesLossesAndRateLimits(t *testing.T) {
	t.Parallel()
	body := fixture(t, "stream_incomplete.sse")
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-ratelimit-remaining-requests", "99")
		rawSSE(w, body)
	})
	req := request("x")
	req.Seed = new(int64(7))
	events, err := drain(t, newProvider(srv), req)
	if err != nil {
		t.Fatal(err)
	}
	start := events[0]
	if len(start.Losses) != 1 || start.Losses[0].Feature != "seed" || start.Losses[0].Severity != core.SeverityDrop {
		t.Errorf("start losses = %+v, want the dropped seed", start.Losses)
	}
	if start.RateLimits == nil || *start.RateLimits.RequestsRemaining != 99 {
		t.Errorf("start rate limits = %+v, want remaining 99", start.RateLimits)
	}
}

func TestStreamEarlyStopClosesConnection(t *testing.T) {
	t.Parallel()
	closed := make(chan struct{})
	srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		rawSSE(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n")
		<-r.Context().Done()
		close(closed)
	})
	for _, err := range newProvider(srv).Stream(t.Context(), request("x")) {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	<-closed
}

func TestStreamContextAlreadyCanceled(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(http.ResponseWriter, *http.Request) { t.Error("server must not be reached") })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := core.Collect(newProvider(srv).Stream(ctx, request("x")))
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindCanceled || ce.Executed {
		t.Errorf("error = %v, want canceled and not executed", err)
	}
}
