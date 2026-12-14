package dreamer_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
)

// growing is a source over items that tests append to.
type growing struct {
	mu    sync.Mutex
	items []dreamer.Evidence
}

func (g *growing) Name() string { return "static" }

func (g *growing) Next(ctx context.Context, cursor []byte, budget int64) ([]dreamer.Evidence, []byte, error) {
	g.mu.Lock()
	src := dreamer.StaticSource("static", g.items...)
	g.mu.Unlock()
	return src.Next(ctx, cursor, budget)
}

func TestStaticSourceConformance(t *testing.T) {
	t.Parallel()
	dreamertest.Run(t, func(t *testing.T) (dreamer.Source, dreamertest.Appender) {
		t.Helper()
		g := &growing{}
		return g, func(_ *testing.T, text string) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.items = append(g.items, dreamer.Evidence{Text: text})
		}
	})
}

func appendFile(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestTextSourceConformance(t *testing.T) {
	t.Parallel()
	dreamertest.Run(t, func(t *testing.T) (dreamer.Source, dreamertest.Appender) {
		t.Helper()
		dir := t.TempDir()
		appendFile(t, filepath.Join(dir, "app.log"), "")
		_ = os.Truncate(filepath.Join(dir, "app.log"), 0)
		src := dreamer.TextSource("log", os.DirFS(dir), []string{"app.log"}, dreamer.WithItemBytes(1))
		return src, func(t *testing.T, text string) {
			t.Helper()
			appendFile(t, filepath.Join(dir, "app.log"), text)
		}
	})
}

func transcriptLine(t *testing.T, typ, role string, content any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": typ, "uuid": "u", "sessionId": "s", "timestamp": "2026-12-14T10:00:00Z",
		"message": map[string]any{"role": role, "content": content},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTranscriptSourceConformance(t *testing.T) {
	t.Parallel()
	dreamertest.Run(t, func(t *testing.T) (dreamer.Source, dreamertest.Appender) {
		t.Helper()
		dir := t.TempDir()
		p := filepath.Join(dir, "s.jsonl")
		appendFile(t, p, transcriptLine(t, "system", "", "boot"))
		src := dreamer.TranscriptSource("chat", os.DirFS(dir), []string{"s.jsonl"})
		return src, func(t *testing.T, text string) {
			t.Helper()
			appendFile(t, p, transcriptLine(t, "user", "user", text))
		}
	})
}

func TestTranscriptSourceFilters(t *testing.T) {
	t.Parallel()
	lines := []string{
		transcriptLine(t, "user", "user", "please remember the release order"),
		transcriptLine(t, "assistant", "assistant", []any{map[string]any{"type": "thinking", "thinking": "secret thoughts"}, map[string]any{"type": "tool_use", "name": "Bash"}}),
		transcriptLine(t, "assistant", "assistant", []any{map[string]any{"type": "text", "text": "Noted: siblings first."}}),
		`{"type":"summary","summary":"skip me"}`,
		`not json`,
	}
	fsys := fstest.MapFS{"s.jsonl": {Data: []byte(strings.Join(lines, "\n") + "\n" + transcriptLine(t, "user", "user", "unfinished"))}}
	src := dreamer.TranscriptSource("chat", fsys, []string{"s.jsonl"}, dreamer.WithMessageBytes(10))
	items, cur, err := src.Next(t.Context(), nil, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Text != "please rem" || items[1].Kind != "assistant" || !items[0].At.Equal(time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("items = %+v", items)
	}
	again, _, err := src.Next(t.Context(), cur, 1<<20)
	if err != nil || len(again) != 0 {
		t.Fatalf("after the cursor: %+v, %v", again, err)
	}
	if _, _, err := src.Next(t.Context(), []byte("{bad"), 10); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Fatalf("bad cursor: %v", err)
	}
	missing := dreamer.TranscriptSource("chat", fsys, []string{"none.jsonl"})
	if _, _, err := missing.Next(t.Context(), nil, 10); err == nil {
		t.Fatal("missing file not reported")
	}
}

func TestTextSourceDetails(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"a.log": {Data: []byte("one\ntwo\nthree\npartial")},
		"b.log": {Data: []byte("bee\n")},
	}
	src := dreamer.TextSource("log", fsys, []string{"a.log", "b.log"})
	items, cur, err := src.Next(t.Context(), nil, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Text != "one\ntwo\nthree\n" || items[0].ID != "a.log@0" || items[1].Text != "bee\n" {
		t.Fatalf("items = %+v", items)
	}
	// The file is rotated: shorter than the cursor, so it is read again.
	fsys["a.log"] = &fstest.MapFile{Data: []byte("new\n")}
	items, _, err = src.Next(t.Context(), cur, 1<<20)
	if err != nil || len(items) != 1 || items[0].Text != "new\n" {
		t.Fatalf("after rotation: %+v, %v", items, err)
	}
	if _, _, err := src.Next(t.Context(), []byte("[1]"), 10); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Fatalf("bad cursor: %v", err)
	}
	static := dreamer.StaticSource("s", dreamer.Evidence{Text: "x"})
	if _, _, err := static.Next(t.Context(), []byte("-1"), 10); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Fatalf("bad static cursor: %v", err)
	}
	if _, _, err := dreamer.TextSource("log", fsys, []string{"none"}).Next(t.Context(), nil, 10); err == nil {
		t.Fatal("missing file not reported")
	}
}

func TestEvidenceBudgetAcrossSources(t *testing.T) {
	t.Parallel()
	b := dreamertest.New(dreamertest.Step{Report: dreamer.Report{NoChange: true}})
	d := newDreamer(t, newStore(t), b,
		dreamer.WithBudget(dreamer.Budget{MaxEvidenceBytes: 10}),
		dreamer.WithSources(
			dreamer.StaticSource("a", dreamer.Evidence{ID: "x", Text: "12345678"}),
			dreamer.StaticSource("b", dreamer.Evidence{ID: "x", Text: "12345678"}),
			dreamer.StaticSource("c", dreamer.Evidence{ID: "x", Text: "never"}),
		))
	if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); err != nil {
		t.Fatal(err)
	}
	ev := b.Inputs()[0].Evidence
	if len(ev) != 2 || ev[0].ID != "a:x" || ev[1].ID != "b:x" || ev[1].Text != "12" {
		t.Fatalf("evidence = %+v", ev)
	}
}

func TestDue(t *testing.T) {
	t.Parallel()
	now := t0.Add(48 * time.Hour)
	trig := dreamer.Trigger{Every: 24 * time.Hour, MinEvidenceBytes: 100, IdleFor: time.Hour}
	cases := []struct {
		name string
		s    dreamer.Schedule
		want bool
	}{
		{"never ran", dreamer.Schedule{PendingBytes: 100}, true},
		{"open proposal", dreamer.Schedule{Open: true, PendingBytes: 100}, false},
		{"too soon", dreamer.Schedule{LastRun: now.Add(-time.Hour), PendingBytes: 100}, false},
		{"little evidence", dreamer.Schedule{LastRun: t0, PendingBytes: 99}, false},
		{"busy", dreamer.Schedule{LastRun: t0, PendingBytes: 100, LastActivity: now.Add(-time.Minute)}, false},
		{"due", dreamer.Schedule{LastRun: t0, PendingBytes: 100, LastActivity: now.Add(-2 * time.Hour)}, true},
	}
	for _, c := range cases {
		if got := dreamer.Due(c.s, now, trig); got != c.want {
			t.Errorf("%s: Due = %v", c.name, got)
		}
	}
}
