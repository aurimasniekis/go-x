package dreamer_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
)

func TestRefusedKeepsCursor(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	bad := dreamer.Op{Kind: dreamer.OpCreate, Path: "bad.md", Content: "---\nname: [unclosed\n---\nx\n"}
	b := dreamertest.New(
		dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{bad}}},
		dreamertest.Step{Report: dreamer.Report{NoChange: true}},
	)
	d := newDreamer(t, s, b, dreamer.WithSources(dreamer.StaticSource("s", dreamer.Evidence{Text: "remember this"})))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != dreamer.StatusRefused || len(p.Accepted) != 0 || len(p.Rejected) != 1 {
		t.Fatalf("proposal = %+v", p)
	}
	p2, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(b.Inputs()[1].Evidence); n != 1 {
		t.Fatalf("evidence offered again: %d items", n)
	}
	// With no rejections the evidence is consumed as before.
	if p2.Status != dreamer.StatusNoChange {
		t.Fatalf("second status = %s", p2.Status)
	}
}

func TestLinksBetweenNewNotes(t *testing.T) {
	t.Parallel()
	mk := func(name, body string) dreamer.Op {
		return dreamer.Op{Kind: dreamer.OpCreate, Path: name + ".md", Content: note(name, "N", body)}
	}
	cases := []struct {
		name     string
		ops      []dreamer.Op
		accepted []string
		reason   string
	}{
		{"mutual links", []dreamer.Op{mk("a", "see [[b]]"), mk("b", "see [[a]]")}, []string{"a.md", "b.md"}, ""},
		{"link to a later note", []dreamer.Op{mk("a", "see [[b]]"), mk("b", "plain")}, []string{"a.md", "b.md"}, ""},
		{"stays dangling", []dreamer.Op{mk("a", "see [[b]]"), mk("c", "plain")}, []string{"c.md"}, "dangling-link"},
		{"dangling after its target is refused", []dreamer.Op{mk("a", "see [[b]]"), {Kind: dreamer.OpCreate, Path: "b.md", Content: "---\nname: [unclosed\n---\nx\n"}, mk("c", "ok")}, []string{"c.md"}, "dangling-link"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			b := dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: c.ops}})
			d := newDreamer(t, s, b, dreamer.WithSources(dreamer.StaticSource("e", dreamer.Evidence{Text: "x"})))
			p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, op := range p.Accepted {
				got = append(got, op.Path)
			}
			if strings.Join(got, ",") != strings.Join(c.accepted, ",") {
				t.Fatalf("accepted %v, want %v; rejected %+v", got, c.accepted, p.Rejected)
			}
			if c.reason == "" && len(p.Rejected) != 0 {
				t.Fatalf("rejected %+v", p.Rejected)
			}
			if c.reason != "" {
				found := false
				for _, r := range p.Rejected {
					found = found || strings.Contains(r.Reason, c.reason)
				}
				if !found {
					t.Fatalf("no rejection with %q: %+v", c.reason, p.Rejected)
				}
			}
		})
	}
}
