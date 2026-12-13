package core_test

import (
	"encoding/json"
	"errors"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
)

func seq(events []core.Event, err error) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		for i := range events {
			if !yield(events[i], nil) {
				return
			}
		}
		if err != nil {
			yield(core.Event{}, err)
		}
	}
}

func TestCollect(t *testing.T) {
	t.Parallel()
	call := core.Part{Kind: core.PartToolCall, ToolCall: &core.ToolCall{ID: "c1", Name: "f"}}
	tests := []struct {
		name     string
		events   []core.Event
		err      error
		wantText string
		wantArgs string
		wantStop core.StopReason
		wantKind core.ErrorKind
		check    func(*testing.T, *core.Response)
	}{
		{
			name: "text and tool call interleaved with usage",
			events: []core.Event{
				{Kind: core.EventStart, ResponseID: "r1", Model: "m"},
				{Kind: core.EventPartStart, Index: 0, Part: &core.Part{Kind: core.PartText}},
				{Kind: core.EventPartStart, Index: 1, Part: &call},
				{Kind: core.EventDelta, Index: 0, Delta: "Hel"},
				{Kind: core.EventDelta, Index: 1, Delta: `{"a":`},
				{Kind: core.EventUsage, Usage: &core.Usage{Input: core.Int64(10)}},
				{Kind: core.EventDelta, Index: 0, Delta: "lo"},
				{Kind: core.EventDelta, Index: 1, Delta: `1}`},
				{Kind: core.EventPartStop, Index: 0},
				{Kind: core.EventPartStop, Index: 1},
				{Kind: core.EventUsage, Usage: &core.Usage{Output: core.Int64(4)}},
				{Kind: core.EventUnknown, Raw: json.RawMessage("{}")},
				{Kind: core.EventStop, Stop: core.StopToolUse},
			},
			wantText: "Hello", wantArgs: `{"a":1}`, wantStop: core.StopToolUse,
			check: func(t *testing.T, r *core.Response) {
				t.Helper()
				if r.ID != "r1" || r.Model != "m" {
					t.Errorf("ID/Model = %q/%q", r.ID, r.Model)
				}
				if r.Usage.Input == nil || *r.Usage.Input != 10 || r.Usage.Output == nil || *r.Usage.Output != 4 {
					t.Errorf("usage not merged: %+v", r.Usage)
				}
				if r.Usage.CacheRead != nil {
					t.Errorf("unreported category must stay nil")
				}
			},
		},
		{
			name: "reasoning and sealed deltas",
			events: []core.Event{
				{Kind: core.EventStart},
				{Kind: core.EventPartStart, Index: 0, Part: &core.Part{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{}}},
				{Kind: core.EventDelta, Index: 0, Delta: "think"},
				{Kind: core.EventPartStart, Index: 1, Part: &core.Part{Kind: core.PartSealed, Sealed: &core.Sealed{Family: "x"}}},
				{Kind: core.EventDelta, Index: 1, Delta: "sig"},
				{Kind: core.EventStop},
			},
			wantStop: core.StopUnknown,
			check: func(t *testing.T, r *core.Response) {
				t.Helper()
				if r.Parts[0].Reasoning.Text != "think" || r.Parts[1].Sealed.Data != "sig" {
					t.Errorf("parts = %+v", r.Parts)
				}
			},
		},
		{
			name:     "no stop",
			events:   []core.Event{{Kind: core.EventStart}},
			wantStop: core.StopUnknown, wantKind: core.ErrorKindProtocol,
		},
		{
			name: "delta without part",
			events: []core.Event{
				{Kind: core.EventStart}, {Kind: core.EventDelta, Index: 3, Delta: "x"},
			},
			wantStop: core.StopUnknown, wantKind: core.ErrorKindProtocol,
		},
		{
			name: "event after stop",
			events: []core.Event{
				{Kind: core.EventStop, Stop: core.StopEndTurn}, {Kind: core.EventStart},
			},
			wantStop: core.StopEndTurn, wantKind: core.ErrorKindProtocol,
		},
		{
			name:     "unknown kind",
			events:   []core.Event{{Kind: "weird"}},
			wantStop: core.StopUnknown, wantKind: core.ErrorKindProtocol,
		},
		{
			name: "stream error keeps partial response",
			events: []core.Event{
				{Kind: core.EventPartStart, Index: 0, Part: &core.Part{Kind: core.PartText}},
				{Kind: core.EventDelta, Index: 0, Delta: "par"},
			},
			err:      &core.Error{Kind: core.ErrorKindOverloaded},
			wantText: "par", wantStop: core.StopUnknown, wantKind: core.ErrorKindOverloaded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resp, err := core.Collect(seq(tt.events, tt.err))
			if tt.wantKind == "" && err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if tt.wantKind != "" && !errors.Is(err, tt.wantKind.Err()) {
				t.Fatalf("error = %v, want kind %q", err, tt.wantKind)
			}
			if resp.Stop != tt.wantStop {
				t.Errorf("stop = %q, want %q", resp.Stop, tt.wantStop)
			}
			if tt.wantText != "" && resp.Text() != tt.wantText {
				t.Errorf("text = %q, want %q", resp.Text(), tt.wantText)
			}
			if tt.wantArgs != "" {
				calls := resp.ToolCalls()
				if len(calls) != 1 || string(calls[0].Arguments) != tt.wantArgs {
					t.Errorf("calls = %+v, want args %s", calls, tt.wantArgs)
				}
			}
			if tt.check != nil {
				tt.check(t, resp)
			}
		})
	}
}

func TestCollectStopsReading(t *testing.T) {
	t.Parallel()
	pulled := 0
	s := func(yield func(core.Event, error) bool) {
		for range 10 {
			pulled++
			if !yield(core.Event{Kind: "weird"}, nil) {
				return
			}
		}
	}
	if _, err := core.Collect(s); err == nil {
		t.Fatal("want error")
	}
	if pulled != 1 {
		t.Errorf("pulled %d events, want 1 (Collect must stop reading on failure)", pulled)
	}
}

func TestRequestValidate(t *testing.T) {
	t.Parallel()
	ok := func() *core.Request {
		return &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}}
	}
	tests := []struct {
		name   string
		mutate func(*core.Request)
		bad    bool
	}{
		{"valid", func(*core.Request) {}, false},
		{"no model", func(r *core.Request) { r.Model = "" }, true},
		{"no messages", func(r *core.Request) { r.Messages = nil }, true},
		{"no role", func(r *core.Request) { r.Messages[0].Role = "" }, true},
		{"bad part", func(r *core.Request) { r.Messages[0].Parts = []core.Part{{Kind: core.PartImage}} }, true},
		{"unknown part", func(r *core.Request) { r.System = []core.Part{{Kind: "zzz"}} }, true},
		{"tool result without id", func(r *core.Request) {
			r.Messages[0].Parts = []core.Part{{Kind: core.PartToolResult, ToolResult: &core.ToolResult{}}}
		}, true},
		{"unnamed tool", func(r *core.Request) { r.Tools = []core.Tool{{}} }, true},
		{"tool choice without name", func(r *core.Request) {
			r.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceTool}
		}, true},
		{"image ok", func(r *core.Request) {
			r.Messages[0].Parts = append(r.Messages[0].Parts, core.ImageURL("https://example.com/a.png"))
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := ok()
			tt.mutate(r)
			err := r.Validate()
			if (err != nil) != tt.bad {
				t.Fatalf("Validate() = %v, want error: %v", err, tt.bad)
			}
			if tt.bad && !errors.Is(err, core.ErrInvalidRequest) {
				t.Errorf("error %v does not match ErrInvalidRequest", err)
			}
		})
	}
	var nilReq *core.Request
	if err := nilReq.Validate(); !errors.Is(err, core.ErrInvalidRequest) {
		t.Errorf("nil request: %v", err)
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	e := &core.Error{Kind: core.ErrorKindRateLimited, Provider: "p", Status: 429, Message: "slow", RetryAfter: time.Second}
	wrapped := errors.Join(errors.New("ctx"), e)
	if !errors.Is(wrapped, core.ErrRateLimited) || errors.Is(wrapped, core.ErrOverloaded) {
		t.Error("sentinel matching is wrong")
	}
	if got, want := e.Error(), "llm p: rate limited (HTTP 429): slow"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !e.Retryable() {
		t.Error("rate limited should be retryable")
	}
	e.Executed = true
	if e.Retryable() {
		t.Error("executed failures must not be retryable")
	}
	cause := errors.New("boom")
	if !errors.Is(&core.Error{Kind: core.ErrorKindNetwork, Err: cause}, cause) {
		t.Error("Unwrap does not expose the cause")
	}
	for kind, retry := range map[core.ErrorKind]bool{
		core.ErrorKindAuthentication: false, core.ErrorKindOverloaded: true, core.ErrorKindUpstream: true,
		core.ErrorKindTimeout: true, core.ErrorKindContextLength: false, core.ErrorKindCanceled: false,
	} {
		if got := (&core.Error{Kind: kind}).Retryable(); got != retry {
			t.Errorf("Retryable(%s) = %v", kind, got)
		}
	}
}

func TestKindForStatus(t *testing.T) {
	t.Parallel()
	tests := map[int]core.ErrorKind{
		400: core.ErrorKindInvalidRequest, 401: core.ErrorKindAuthentication, 402: core.ErrorKindQuotaExhausted,
		403: core.ErrorKindPermission, 404: core.ErrorKindNotFound, 408: core.ErrorKindTimeout,
		413: core.ErrorKindContextLength, 429: core.ErrorKindRateLimited, 500: core.ErrorKindUpstream,
		503: core.ErrorKindOverloaded, 529: core.ErrorKindOverloaded, 504: core.ErrorKindTimeout,
		200: core.ErrorKindProtocol,
	}
	for status, want := range tests {
		if got := core.KindForStatus(status); got != want {
			t.Errorf("KindForStatus(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"7", 7 * time.Second, true},
		{" 15 ", 15 * time.Second, true},
		{"1.5", 0, false},
		{"1e3", 0, false},
		{"NaN", 0, false},
		{"nan", 0, false},
		{"Inf", 0, false},
		{"-0", 0, false},
		{"+5", 0, false},
		{"99999999999999999999", 0, false},
		{"0", 0, true},
		{"Fri, 02 Jan 2026 03:04:15 GMT", 10 * time.Second, true},
		{"Fri, 02 Jan 2026 03:00:00 GMT", 0, false},
		{"-3", 0, false},
		{"soon", 0, false},
		{"", 0, false},
	}
	for _, tt := range tests {
		got, ok := core.ParseRetryAfter(tt.in, now)
		if got != tt.want || ok != tt.ok {
			t.Errorf("ParseRetryAfter(%q) = %v, %v; want %v, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestCollectDoesNotAliasEvents(t *testing.T) {
	t.Parallel()
	events := []core.Event{
		{Kind: core.EventStart},
		{Kind: core.EventPartStart, Index: 0, Part: &core.Part{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{}}},
		{Kind: core.EventDelta, Index: 0, Delta: "think"},
		{Kind: core.EventPartStop, Index: 0},
		{Kind: core.EventPartStart, Index: 1, Part: &core.Part{Kind: core.PartSealed, Sealed: &core.Sealed{}}},
		{Kind: core.EventDelta, Index: 1, Delta: "sig"},
		{Kind: core.EventPartStop, Index: 1},
		{Kind: core.EventStop, Stop: core.StopEndTurn},
	}
	r1, err := core.Collect(seq(events, nil))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := core.Collect(seq(events, nil))
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range []*core.Response{r1, r2} {
		if got := r.Parts[0].Reasoning.Text; got != "think" {
			t.Errorf("response %d reasoning = %q, want %q", i+1, got, "think")
		}
		if got := r.Parts[1].Sealed.Data; got != "sig" {
			t.Errorf("response %d sealed = %q, want %q", i+1, got, "sig")
		}
	}
	if events[1].Part.Reasoning.Text != "" || events[4].Part.Sealed.Data != "" {
		t.Error("Collect modified its input events")
	}
}

func TestCollectToolCallWithoutCall(t *testing.T) {
	t.Parallel()
	events := []core.Event{
		{Kind: core.EventPartStart, Index: 0, Part: &core.Part{Kind: core.PartToolCall}},
		{Kind: core.EventDelta, Index: 0, Delta: "{}"},
		{Kind: core.EventStop, Stop: core.StopToolUse},
	}
	_, err := core.Collect(seq(events, nil))
	if !errors.Is(err, core.ErrProtocol) {
		t.Errorf("error = %v, want core.ErrProtocol", err)
	}
}

func FuzzCollect(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 6})
	f.Add([]byte{0, 1, 2, 2, 3, 4, 5, 6, 1, 2})
	f.Fuzz(func(t *testing.T, in []byte) {
		var events []core.Event
		for i, b := range in {
			ev := core.Event{Index: int(b>>4) % 3}
			switch b % 7 {
			case 0:
				ev.Kind = core.EventStart
			case 1:
				ev.Kind = core.EventPartStart
				ev.Index = i % 3
				kinds := []core.PartKind{core.PartText, core.PartReasoning, core.PartSealed, core.PartToolCall}
				p := core.Part{Kind: kinds[int(b>>4)%len(kinds)]}
				switch p.Kind {
				case core.PartReasoning:
					p.Reasoning = &core.ReasoningText{}
				case core.PartSealed:
					p.Sealed = &core.Sealed{}
				case core.PartToolCall:
					p.ToolCall = &core.ToolCall{ID: "c", Name: "f"}
				default:
				}
				ev.Part = &p
			case 2:
				ev.Kind = core.EventDelta
				ev.Delta = "{}"
			case 3:
				ev.Kind = core.EventPartStop
			case 4:
				ev.Kind = core.EventUsage
				ev.Usage = &core.Usage{}
			case 5:
				ev.Kind = core.EventUnknown
			case 6:
				ev.Kind = core.EventStop
				ev.Stop = core.StopEndTurn
			}
			events = append(events, ev)
		}
		resp, err := core.Collect(seq(events, nil))
		if resp == nil {
			t.Fatal("Collect returned a nil response")
		}
		if coretest.ValidateEvents(events) == nil && err != nil {
			t.Errorf("valid sequence rejected: %v", err)
		}
	})
}

func TestScrubAndLosses(t *testing.T) {
	t.Parallel()
	if got := core.Scrub("key sk-1 and sk-1 again, empty", "sk-1", ""); strings.Contains(got, "sk-1") {
		t.Errorf("Scrub = %q", got)
	}
	losses := []core.Loss{{Feature: "a", Severity: core.SeverityDrop}, {Feature: "b", Severity: core.SeverityReject}}
	err := core.CheckLosses(losses, false)
	var le *core.LossError
	if !errors.As(err, &le) || len(le.Losses) != 2 || !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("CheckLosses = %v", err)
	}
	if !strings.Contains(err.Error(), "b (reject)") {
		t.Errorf("message = %q", err.Error())
	}
	if core.CheckLosses(losses, true) != nil || core.CheckLosses(losses[:1], false) != nil {
		t.Error("CheckLosses should pass when allowed or when nothing is rejected")
	}
}

func TestRequirements(t *testing.T) {
	t.Parallel()
	yes := true
	img := core.Part{Kind: core.PartImage, Media: &core.Media{URL: "u"}}
	tests := []struct {
		name string
		req  *core.Request
		want core.Capabilities
	}{
		{"nil", nil, core.Capabilities{}},
		{"plain", &core.Request{Messages: []core.Message{core.User("hi")}}, core.Capabilities{}},
		{
			"vision", &core.Request{Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{img}}}},
			core.Capabilities{Vision: core.Yes},
		},
		{"pdf and cache", &core.Request{Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{
			core.Document("application/pdf", []byte("x"), "t").WithCache(core.CacheControl{}),
		}}}}, core.Capabilities{PDF: core.Yes, PromptCache: core.Yes}},
		{
			"tools", &core.Request{Tools: []core.Tool{{Name: "f"}}, ParallelToolCalls: &yes},
			core.Capabilities{Tools: core.Yes, ParallelTools: core.Yes},
		},
		{"tool history", &core.Request{Messages: []core.Message{{Role: core.RoleTool, Parts: []core.Part{
			core.ToolResultText("c", "ok", false),
		}}}}, core.Capabilities{Tools: core.Yes}},
		{
			"json schema", &core.Request{ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONSchema}},
			core.Capabilities{StructuredOutput: core.Yes},
		},
		{"text format", &core.Request{ResponseFormat: &core.ResponseFormat{Kind: core.FormatText}}, core.Capabilities{}},
		{
			"reasoning", &core.Request{Reasoning: &core.ReasoningConfig{Effort: core.EffortHigh}},
			core.Capabilities{Reasoning: core.Yes},
		},
		{"reasoning none", &core.Request{Reasoning: &core.ReasoningConfig{Effort: core.EffortNone}}, core.Capabilities{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := core.Requirements(tt.req); got != tt.want {
				t.Errorf("Requirements = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCapabilitiesMissing(t *testing.T) {
	t.Parallel()
	have := core.Capabilities{Tools: core.Yes, Vision: core.No}
	need := core.Capabilities{Tools: core.Yes, Vision: core.Yes, PDF: core.Yes}
	missing, unknown := have.Missing(need)
	if len(missing) != 1 || missing[0] != "vision" || len(unknown) != 1 || unknown[0] != "pdf" {
		t.Errorf("Missing = %v, %v", missing, unknown)
	}
	if core.Unknown.String() != "unknown" || core.Yes.String() != "yes" || core.No.String() != "no" {
		t.Error("Tri.String")
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	var zero core.Usage
	if zero.UncachedInput() != nil {
		t.Error("unknown input must give nil")
	}
	u := core.Usage{Input: core.Int64(100), CacheRead: core.Int64(30), CacheWrite: core.Int64(10), InputIncludesCache: true}
	if got := *u.UncachedInput(); got != 60 {
		t.Errorf("included: %d", got)
	}
	u.InputIncludesCache = false
	if got := *u.UncachedInput(); got != 100 {
		t.Errorf("excluded: %d", got)
	}
	u = core.Usage{Input: core.Int64(5), CacheRead: core.Int64(30), InputIncludesCache: true}
	if got := *u.UncachedInput(); got != 0 {
		t.Errorf("clamp: %d", got)
	}
	m := core.Usage{Input: core.Int64(1), InputIncludesCache: true}.Merge(core.Usage{Output: core.Int64(2)})
	if *m.Input != 1 || *m.Output != 2 || m.InputIncludesCache {
		t.Errorf("Merge = %+v", m)
	}
	if m2 := m.Merge(core.Usage{}); m2.InputIncludesCache != m.InputIncludesCache {
		t.Error("empty merge must keep flags")
	}
}

func TestResponseHelpers(t *testing.T) {
	t.Parallel()
	type out struct {
		A int `json:"a"`
	}
	tests := []struct {
		name string
		text string
		want out
		err  error
		bad  bool
	}{
		{"plain", `{"a":1}`, out{1}, nil, false},
		{"fenced", "```json\n{\"a\":2}\n```", out{2}, nil, false},
		{"empty", "  ", out{}, core.ErrNoText, true},
		{"invalid", "nope", out{}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &core.Response{Parts: []core.Part{core.Text(tt.text)}}
			got, err := core.DecodeJSON[out](r)
			if (err != nil) != tt.bad || (tt.err != nil && !errors.Is(err, tt.err)) {
				t.Fatalf("err = %v", err)
			}
			if got != tt.want {
				t.Errorf("got %+v", got)
			}
		})
	}
	r := &core.Response{Parts: []core.Part{
		core.Text("a"), core.ToolCallPart("1", "f", json.RawMessage(`{"x":1}`)), core.Text("b"),
	}}
	if r.Text() != "ab" || len(r.ToolCalls()) != 1 || r.Message().Role != core.RoleAssistant {
		t.Error("Text/ToolCalls/Message")
	}
	var args struct{ X int }
	if err := r.ToolCalls()[0].Decode(&args); err != nil || args.X != 1 {
		t.Errorf("Decode: %v %+v", err, args)
	}
	if err := (core.ToolCall{Name: "g"}).Decode(&args); err != nil {
		t.Errorf("empty args: %v", err)
	}
	if err := (core.ToolCall{Name: "g", Arguments: json.RawMessage("{")}).Decode(&args); err == nil {
		t.Error("want decode error")
	}
}

func TestCost(t *testing.T) {
	t.Parallel()
	p := core.Pricing{Currency: "USD", Input: "3", Output: "15", CacheRead: "0.30", CacheWrite: "3.75"}
	tests := []struct {
		name    string
		p       core.Pricing
		u       core.Usage
		want    int64
		wantErr error
	}{
		{"simple", p, core.Usage{Input: core.Int64(1_000_000), Output: core.Int64(1_000_000)}, 180_000_000_000, nil},
		{"one token", p, core.Usage{Input: core.Int64(1), Output: core.Int64(0)}, 30_000, nil},
		{"cache excluded from input", p, core.Usage{
			Input: core.Int64(1000), Output: core.Int64(0),
			CacheRead: core.Int64(1_000_000), CacheWrite: core.Int64(1_000_000),
		}, 30_000_000 + 3_000_000_000 + 37_500_000_000, nil},
		{"cache included in input", p, core.Usage{
			Input: core.Int64(1_000_000), Output: core.Int64(0),
			CacheRead: core.Int64(400_000), InputIncludesCache: true,
		}, 600_000*3*10_000 + 400_000*3_000, nil},
		{
			"cache defaults to input rate",
			core.Pricing{Currency: "USD", Input: "2", Output: "4"},
			core.Usage{Input: core.Int64(0), Output: core.Int64(0), CacheRead: core.Int64(1_000_000)},
			20_000_000_000, nil,
		},
		{"reasoning extra when not included", p, core.Usage{Input: core.Int64(0), Output: core.Int64(500_000), Reasoning: core.Int64(500_000)}, 150_000_000_000, nil},
		{"reasoning included", p, core.Usage{Input: core.Int64(0), Output: core.Int64(500_000), Reasoning: core.Int64(500_000), OutputIncludesReasoning: true}, 75_000_000_000, nil},
		{"half even down", core.Pricing{Input: "0.00005", Output: "0"}, core.Usage{Input: core.Int64(1), Output: core.Int64(0)}, 0, nil},
		{"half even up to even", core.Pricing{Input: "0.00015", Output: "0"}, core.Usage{Input: core.Int64(1), Output: core.Int64(0)}, 2, nil},
		{"half even stays even", core.Pricing{Input: "0.00025", Output: "0"}, core.Usage{Input: core.Int64(1), Output: core.Int64(0)}, 2, nil},
		{"unknown input", p, core.Usage{Output: core.Int64(1)}, 0, core.ErrUnknownUsage},
		{"unknown output", p, core.Usage{Input: core.Int64(1)}, 0, core.ErrUnknownUsage},
		{"unpriced", core.Pricing{Output: "1"}, core.Usage{Input: core.Int64(1), Output: core.Int64(1)}, 0, core.ErrUnpriced},
		{"bad rate", core.Pricing{Input: "x", Output: "1"}, core.Usage{Input: core.Int64(1), Output: core.Int64(1)}, 0, core.ErrBadRate},
		{"negative rate", core.Pricing{Input: "-1", Output: "1"}, core.Usage{Input: core.Int64(1), Output: core.Int64(1)}, 0, core.ErrBadRate},
		{"overflow", core.Pricing{Input: "1000000000000", Output: "0"}, core.Usage{Input: core.Int64(1 << 60), Output: core.Int64(0)}, 0, core.ErrCostOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.p.Cost(tt.u)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err == nil && got.Amount != tt.want {
				t.Errorf("amount = %d, want %d", got.Amount, tt.want)
			}
		})
	}
}

func TestCostRejectsNonDecimalRates(t *testing.T) {
	t.Parallel()
	for _, rate := range []core.Rate{"1/3", "0x10", "1e-3", "-1", "+1", ".5", "5.", "1_0", " 1"} {
		p := core.Pricing{Currency: "USD", Input: rate, Output: "1"}
		if _, err := p.Cost(core.Usage{Input: core.Int64(1), Output: core.Int64(1)}); !errors.Is(err, core.ErrBadRate) {
			t.Errorf("rate %q: error = %v, want core.ErrBadRate", rate, err)
		}
	}
}

func TestCostAddAndString(t *testing.T) {
	t.Parallel()
	a := core.Cost{Currency: "USD", Amount: 5}
	if s, err := (core.Cost{}).Add(a); err != nil || s != a {
		t.Errorf("zero add = %+v, %v", s, err)
	}
	if _, err := a.Add(core.Cost{Currency: "EUR", Amount: 1}); !errors.Is(err, core.ErrCurrencyMismatch) {
		t.Errorf("mismatch: %v", err)
	}
	if _, err := a.Add(core.Cost{Currency: "USD", Amount: 1<<63 - 1}); !errors.Is(err, core.ErrCostOverflow) {
		t.Errorf("overflow: %v", err)
	}
	tests := []struct {
		c    core.Cost
		want string
	}{
		{core.Cost{Currency: "USD"}, "0.00 USD"},
		{core.Cost{Currency: "USD", Amount: 123_000_000}, "0.0123 USD"},
		{core.Cost{Currency: "USD", Amount: 5}, "0.0000000005 USD"},
		{core.Cost{Amount: 25_000_000_000}, "2.50"},
		{core.Cost{Currency: "USD", Amount: -15_000_000_000}, "-1.50 USD"},
		{core.Cost{Amount: -1 << 63}, "-922337203.6854775808"},
	}
	for _, tt := range tests {
		if got := tt.c.String(); got != tt.want {
			t.Errorf("String(%+v) = %q, want %q", tt.c, got, tt.want)
		}
	}
}

func TestWrapAndGenerateViaStream(t *testing.T) {
	t.Parallel()
	var order []string
	mw := func(name string) core.Middleware {
		return func(p core.Provider) core.Provider {
			order = append(order, name)
			return p
		}
	}
	fake := coretest.NewFake(coretest.Step{Response: &core.Response{Parts: []core.Part{core.Text("hi")}, Stop: core.StopEndTurn}})
	p := core.Wrap(fake, mw("a"), mw("b"))
	if len(order) != 2 || order[0] != "b" || order[1] != "a" {
		t.Errorf("middleware applied in order %v; the first must be outermost (applied last)", order)
	}
	resp, err := core.GenerateViaStream(t.Context(), p, &core.Request{Model: "m", Messages: []core.Message{core.User("x")}})
	if err != nil || resp.Text() != "hi" {
		t.Fatalf("GenerateViaStream = %v, %v", resp, err)
	}
}
