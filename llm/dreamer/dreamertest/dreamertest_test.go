package dreamertest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
)

func TestRunWithStaticSource(t *testing.T) {
	t.Parallel()
	dreamertest.Run(t, func(t *testing.T) (dreamer.Source, dreamertest.Appender) {
		t.Helper()
		s := &src{}
		return s, func(_ *testing.T, text string) { s.items = append(s.items, dreamer.Evidence{Text: text}) }
	})
}

type src struct{ items []dreamer.Evidence }

func (s *src) Name() string { return "s" }

func (s *src) Next(ctx context.Context, c []byte, budget int64) ([]dreamer.Evidence, []byte, error) {
	return dreamer.StaticSource("s", s.items...).Next(ctx, c, budget)
}

func TestBackend(t *testing.T) {
	t.Parallel()
	b := dreamertest.New(
		dreamertest.Step{Report: dreamer.Report{Summary: "one"}},
		dreamertest.Step{Check: func(*dreamer.Input) error { return errors.New("bad input") }},
		dreamertest.Step{Err: dreamer.ErrBudget, Report: dreamer.Report{Summary: "partial"}},
		dreamertest.Step{Err: errors.New("down")},
		dreamertest.Step{Write: map[string]string{"a.md": "x"}},
	)
	in := &dreamer.Input{}
	if out, err := b.Dream(t.Context(), in); err != nil || out.Report.Summary != "one" {
		t.Fatalf("step 1: %v %v", out, err)
	}
	if _, err := b.Dream(t.Context(), in); err == nil {
		t.Fatal("check error lost")
	}
	if out, err := b.Dream(t.Context(), in); !errors.Is(err, dreamer.ErrBudget) || out == nil {
		t.Fatalf("budget step: %v %v", out, err)
	}
	if out, err := b.Dream(t.Context(), in); err == nil || out != nil {
		t.Fatal("error step")
	}
	if _, err := b.Dream(t.Context(), in); err == nil {
		t.Fatal("Write without a workspace")
	}
	if _, err := b.Dream(t.Context(), in); !errors.Is(err, dreamertest.ErrScriptExhausted) {
		t.Fatalf("exhausted: %v", err)
	}
	if b.Workspace() || !dreamertest.NewWorkspace().Workspace() {
		t.Fatal("workspace mode")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b.Push(dreamertest.Step{})
	if _, err := b.Dream(ctx, in); err == nil {
		t.Fatal("canceled context")
	}
	if len(b.Inputs()) != 7 {
		t.Fatalf("inputs = %d", len(b.Inputs()))
	}
}
