package dreamer_test

import (
	"bytes"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/redact"
)

func TestOptions(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	var logs bytes.Buffer
	fake := coretest.NewFake(mergeSteps(reply(t, dreamer.Report{NoChange: true}), func(r *core.Request) error {
		switch {
		case !strings.Contains(r.System[0].Text, "Prefer short notes."):
			return errors.New("instructions missing")
		case !strings.Contains(r.Messages[0].Parts[0].Text, redact.Redacted):
			return errors.New("custom redactor not applied")
		case r.Temperature == nil:
			return errors.New("WithRequest not applied")
		}
		return nil
	}))
	zero := 0.0
	red := redact.New(redact.WithPatterns(regexp.MustCompile("codeword")))
	d, err := dreamer.New(s, dreamer.Model(fake, "m", dreamer.WithRequest(func(r *core.Request) { r.Temperature = &zero })),
		dreamer.WithInstructions("Prefer short notes."),
		dreamer.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
		dreamer.WithRedactor(red),
		dreamer.WithFeedbackLimit(0),
		dreamer.WithAuthor("night-shift"),
		dreamer.WithStateScope(memory.MustParseScope("ops/dreams")),
		dreamer.WithSources(dreamer.StaticSource("s", dreamer.Evidence{Text: "the codeword is here"})),
	)
	if err != nil {
		t.Fatal(err)
	}
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.ID) < 20 || !strings.Contains(p.ID, "-") {
		t.Fatalf("default ID = %q", p.ID)
	}
	if !strings.Contains(logs.String(), "proposal stored") || strings.Contains(logs.String(), "codeword") {
		t.Fatalf("logs = %q", logs.String())
	}
	log, err := s.Collection(memory.MustParseScope("ops/dreams")).Log(t.Context(), "", 1)
	if err != nil || len(log) != 1 || log[0].Author != "night-shift" {
		t.Fatalf("state log = %+v, %v", log, err)
	}
}

func TestWorkspaceIgnoresIndexEdits(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seed(t, s, demo, map[string]string{"dir/a.md": note("a", "A", "x")})
	b := dreamertest.NewWorkspace(dreamertest.Step{
		Write:  map[string]string{"MEMORY.md": "mine now", "dir/b.md": note("b", "B", "y")},
		Report: dreamer.Report{Ops: []dreamer.Op{{Kind: dreamer.OpMove, Path: "dir/c.md", From: []string{"dir/a.md"}, Evidence: []dreamer.Ref{{ID: "memory:dir/a.md"}}}, {Kind: dreamer.OpCreate, Path: "dir/b.md"}}},
	})
	d := newDreamer(t, s, b, dreamer.WithWorkDir(t.TempDir()))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Accepted) != 1 || p.Accepted[0].Path != "dir/b.md" || len(p.Rejected) != 1 || !strings.Contains(p.Rejected[0].Reason, "does not match") {
		t.Fatalf("proposal = %+v", p)
	}
}
