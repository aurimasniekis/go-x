package coretest_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
)

func TestFakeConformance(t *testing.T) {
	t.Parallel()
	coretest.Conformance(t, coretest.FakeFactory)
}

func req() *core.Request {
	return &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}}
}

func TestFakeForRepeats(t *testing.T) {
	t.Parallel()
	f := coretest.FakeFor(coretest.Scenario{Text: "hi", Stop: core.StopEndTurn})
	for i := range 40 {
		resp, err := f.Generate(t.Context(), req())
		if err != nil || resp.Text() != "hi" {
			t.Fatalf("call %d: %v %v", i+1, resp, err)
		}
	}
}

func TestFakeScript(t *testing.T) {
	t.Parallel()
	boom := &core.Error{Kind: core.ErrorKindOverloaded}
	f := coretest.NewFake(
		coretest.Step{Response: &core.Response{Parts: []core.Part{core.Text("one")}, Stop: core.StopEndTurn}},
		coretest.Step{Err: boom},
		coretest.Step{Check: func(*core.Request) error { return errors.New("nope") }},
		coretest.Step{Events: coretest.EventsOf(&core.Response{Parts: []core.Part{core.Text("two")}, Stop: core.StopEndTurn}), Err: boom},
	)
	f.ProviderName = "scripted"
	if f.Name() != "scripted" {
		t.Error("name")
	}
	resp, err := f.Generate(t.Context(), req())
	if err != nil || resp.Text() != "one" {
		t.Fatalf("step 1: %v %v", resp, err)
	}
	_, err = f.Generate(t.Context(), req())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindOverloaded || ce.Provider != "scripted" {
		t.Errorf("step 2: %v", err)
	}
	if _, err = f.Generate(t.Context(), req()); !errors.Is(err, core.ErrInvalidRequest) {
		t.Errorf("step 3: %v", err)
	}
	var sb strings.Builder
	var last error
	for ev, err := range f.Stream(t.Context(), req()) {
		if err != nil {
			last = err
			break
		}
		if ev.Kind == core.EventDelta {
			sb.WriteString(ev.Delta)
		}
	}
	if texts := sb.String(); texts != "two" || !errors.Is(last, core.ErrOverloaded) {
		t.Errorf("step 4: %q %v", texts, last)
	}
	if _, err := f.Generate(t.Context(), req()); !errors.Is(err, coretest.ErrScriptExhausted) {
		t.Errorf("exhausted: %v", err)
	}
	if len(f.Calls()) != 5 {
		t.Errorf("calls = %d", len(f.Calls()))
	}
	if _, err := f.Generate(t.Context(), &core.Request{}); !errors.Is(err, core.ErrInvalidRequest) {
		t.Errorf("invalid: %v", err)
	}
	f.Push(coretest.Step{Response: &core.Response{}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.Generate(ctx, req()); !errors.Is(err, core.ErrCanceled) {
		t.Errorf("canceled: %v", err)
	}
	f.ModelList = []core.ModelInfo{{ID: "m"}}
	if ms, _ := f.Models(t.Context()); len(ms) != 1 {
		t.Error("models")
	}
	var _ core.ModelLister = f
	var _ core.Provider = f
}

func TestValidateEvents(t *testing.T) {
	t.Parallel()
	part := &core.Part{Kind: core.PartText}
	tests := []struct {
		name string
		evs  []core.Event
		bad  bool
	}{
		{"ok", []core.Event{{Kind: core.EventStart}, {Kind: core.EventPartStart, Part: part}, {Kind: core.EventDelta}, {Kind: core.EventPartStop}, {Kind: core.EventUsage}, {Kind: core.EventStop}}, false},
		{"empty", nil, true},
		{"no start", []core.Event{{Kind: core.EventStop}}, true},
		{"double start", []core.Event{{Kind: core.EventStart}, {Kind: core.EventStart}}, true},
		{"bad index", []core.Event{{Kind: core.EventStart}, {Kind: core.EventPartStart, Index: 2, Part: part}}, true},
		{"delta not open", []core.Event{{Kind: core.EventStart}, {Kind: core.EventDelta}}, true},
		{"open at stop", []core.Event{{Kind: core.EventStart}, {Kind: core.EventPartStart, Part: part}, {Kind: core.EventStop}}, true},
		{"after stop", []core.Event{{Kind: core.EventStart}, {Kind: core.EventStop}, {Kind: core.EventUsage}}, true},
		{"no stop", []core.Event{{Kind: core.EventStart}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := coretest.ValidateEvents(tt.evs); (err != nil) != tt.bad {
				t.Errorf("err = %v, want bad=%v", err, tt.bad)
			}
		})
	}
}
