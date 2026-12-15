package dreamer_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
)

func TestWorkspaceDiffMustMatchReport(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seed(t, s, demo, map[string]string{
		"a.md": note("a", "A", "alpha"),
		"b.md": note("b", "B", "beta"),
		"c.md": note("c", "C", "gamma"),
	})
	var ws string
	b := dreamertest.NewWorkspace(dreamertest.Step{
		Check: func(in *dreamer.Input) error {
			ws = in.Dir
			mem := filepath.Join(in.Dir, dreamer.MemoryDir)
			if _, err := os.Stat(filepath.Join(mem, "MEMORY.md")); err != nil {
				return errors.New("no generated index in the workspace")
			}
			if err := os.Symlink("a.md", filepath.Join(mem, "link.md")); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(mem, ".scratch.md"), []byte("notes to self"), 0o600)
		},
		Write: map[string]string{
			"a.md":          note("a", "A", "alpha\nmore"),
			"new.md":        note("new", "New", "fresh"),
			"unreported.md": note("unreported", "U", "sneaky"),
			"MEMORY.md":     "edited index",
		},
		Remove: []string{"b.md"},
		Report: dreamer.Report{Summary: "edits", Ops: []dreamer.Op{
			{Kind: dreamer.OpUpdate, Path: "a.md"},
			{Kind: dreamer.OpCreate, Path: "new.md"},
			{Kind: dreamer.OpDelete, Path: "b.md", Evidence: []dreamer.Ref{{ID: "memory:a.md"}}},
			{Kind: dreamer.OpUpdate, Path: "c.md", Content: note("c", "C", "claimed")},
			{Kind: dreamer.OpDelete, Path: "missing.md", Evidence: []dreamer.Ref{{ID: "memory:a.md"}}},
		}},
	})
	d := newDreamer(t, s, b, dreamer.WithWorkDir(t.TempDir()))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	var acc []string
	for _, op := range p.Accepted {
		acc = append(acc, string(op.Kind)+" "+op.Path)
	}
	if !slices.Equal(acc, []string{"update a.md", "create new.md", "delete b.md"}) {
		t.Fatalf("accepted %v", acc)
	}
	if !strings.Contains(p.Accepted[0].Content, "more") {
		t.Fatalf("content not taken from the workspace: %q", p.Accepted[0].Content)
	}
	want := map[string]string{
		"c.md":          "does not match",
		"missing.md":    "does not apply",
		"unreported.md": "unreported workspace change",
		"link.md":       "symbolic link",
		".scratch.md":   "hidden file",
	}
	for _, r := range p.Rejected {
		if w, ok := want[r.Op.Path]; ok && strings.Contains(r.Reason, w) {
			delete(want, r.Op.Path)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing rejections %v in %+v", want, p.Rejected)
	}
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatalf("workspace left behind: %v", err)
	}
}

func structuredResult(tb testing.TB, r dreamer.Report) string {
	tb.Helper()
	line := map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "result": "done",
		"duration_ms": 100, "duration_api_ms": 80, "num_turns": 4, "stop_reason": "end_turn",
		"total_cost_usd": 0.25, "usage": map[string]any{"input_tokens": 1000, "output_tokens": 200},
		"session_id": headlesstest.SessionID, "structured_output": r,
	}
	b, err := json.Marshal(line)
	if err != nil {
		tb.Fatal(err)
	}
	return string(b)
}

func fakeHeadless(tb testing.TB, steps ...headlesstest.Step) (*headless.Client, *headlesstest.Fake) {
	tb.Helper()
	f, err := headlesstest.New(headlesstest.Script(steps))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = f.Close() })
	return headless.New(headless.WithBinary(f.Path())), f
}

func TestHeadlessBackend(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seed(t, s, demo, map[string]string{"a.md": note("a", "A", "alpha")})
	rep := dreamer.Report{
		Summary: "a looks stale", Ops: []dreamer.Op{{Kind: dreamer.OpFlag, Path: "a.md", Flag: "stale"}},
		Findings: []dreamer.Finding{{Kind: dreamer.FindingStale, Text: "a is old"}},
	}
	client, fake := fakeHeadless(t, headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(headlesstest.SessionID), structuredResult(t, rep)), headlesstest.WaitEOF())
	d := newDreamer(t, s, dreamer.Headless(client), dreamer.WithWorkDir(t.TempDir()),
		dreamer.WithBudget(dreamer.Budget{MaxTurns: 7, MaxCost: core.Cost{Currency: "USD", Amount: core.CostUnit}}),
		dreamer.WithSources(dreamer.StaticSource("chat", dreamer.Evidence{Text: "a is old now"})))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != dreamer.StatusNoChange || len(p.Accepted) != 1 || len(p.Report.Findings) != 1 {
		t.Fatalf("proposal = %+v", p)
	}
	if p.Spend.Turns != 4 || p.Spend.Cost.Amount != core.CostUnit/4 || *p.Spend.Usage.Input != 1000 {
		t.Fatalf("spend = %+v", p.Spend)
	}
	calls, err := fake.Calls()
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls: %v %v", calls, err)
	}
	args := strings.Join(calls[0].Args, " ")
	for _, want := range []string{
		"--tools=Read,Glob,Grep,Edit,Write", "--allowedTools=Read(./**),Edit(./memory/**),Write(./memory/**)",
		"--strict-mcp-config", "--setting-sources=", "--permission-mode=acceptEdits", "--json-schema=", "--max-turns=7", "--max-budget-usd=1", "--no-session-persistence",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("args miss %q: %s", want, args)
		}
	}
	if !strings.Contains(args, "autoMemoryEnabled") || !strings.Contains(args, "false") {
		t.Errorf("auto memory setting missing: %s", args)
	}
	if v, ok := calls[0].Getenv("CLAUDE_CODE_DISABLE_AUTO_MEMORY"); !ok || v != "1" {
		t.Errorf("CLAUDE_CODE_DISABLE_AUTO_MEMORY = %q, %v", v, ok)
	}
	if !strings.Contains(filepath.Base(calls[0].Dir), "dream-") {
		t.Errorf("not run in the workspace: %s", calls[0].Dir)
	}
}

func TestHeadlessFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		steps []headlesstest.Step
		want  error
	}{
		{"bad report", []headlesstest.Step{headlesstest.Handshake(), headlesstest.Expect("user"), headlesstest.Emit(headlesstest.Init(headlesstest.SessionID), headlesstest.Result("no json")), headlesstest.WaitEOF()}, dreamer.ErrBadReport},
		{"crash", []headlesstest.Step{headlesstest.Handshake(), headlesstest.Exit(3)}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			client, _ := fakeHeadless(t, c.steps...)
			d := newDreamer(t, newStore(t), dreamer.Headless(client), dreamer.WithWorkDir(t.TempDir()))
			_, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
			if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
	t.Run("budget", func(t *testing.T) {
		t.Parallel()
		client, _ := fakeHeadless(t, headlesstest.Handshake(), headlesstest.Expect("user"),
			headlesstest.Emit(headlesstest.Init(headlesstest.SessionID), headlesstest.ErrorResult("error_max_budget_usd", "budget")), headlesstest.WaitEOF())
		d := newDreamer(t, newStore(t), dreamer.Headless(client), dreamer.WithWorkDir(t.TempDir()))
		p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
		if err != nil {
			t.Fatal(err)
		}
		if !p.BudgetExhausted || p.Spend.Cost.Amount == 0 {
			t.Fatalf("proposal = %+v", p)
		}
	})
	t.Run("options", func(t *testing.T) {
		t.Parallel()
		d := newDreamer(t, newStore(t), dreamer.Headless(nil))
		if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, dreamer.ErrInvalidOption) {
			t.Fatalf("nil client: %v", err)
		}
		client, _ := fakeHeadless(t, headlesstest.Exit(0))
		d = newDreamer(t, newStore(t), dreamer.Headless(client, dreamer.WithHeadlessOptions(headless.WithModel("x"))),
			dreamer.WithBudget(dreamer.Budget{MaxCost: core.Cost{Currency: "EUR", Amount: 1}}))
		if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, dreamer.ErrInvalidOption) {
			t.Fatalf("EUR budget: %v", err)
		}
	})
}
