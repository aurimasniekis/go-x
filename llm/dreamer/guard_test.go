package dreamer_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// guardBase builds a collection with ordinary, pinned, linked and protected
// notes and an open (legacy) conflict sibling, and returns the sibling's path and the
// revision that wrote it.
func guardBase(t *testing.T, s *memory.Store) (sibling, rev string) {
	t.Helper()
	seed(t, s, demo, map[string]string{
		"keep.md":         note("keep", "Kept", "line one\nline two\nline three\nline four"),
		"pin.md":          "---\nname: pin\ndescription: Pinned\npinned: true\n---\nrule\n",
		"link.md":         note("link", "Links", "see [[keep]]"),
		"policies/law.md": note("law", "A policy", "never do X"),
		"c.md":            note("c", "C", "base"),
		"spare.md":        note("spare", "Spare", "unused"),
	})
	head, _ := s.Collection(demo).Head(t.Context())
	if _, err := s.Commit(t.Context(), demo, head, []memory.Change{{Op: memory.OpPut, Path: ".memory/policy.json", Data: []byte(`{"protected": ["policies/"]}`)}}, memory.Meta{Policy: true}); err != nil {
		t.Fatal(err)
	}
	head, _ = s.Collection(demo).Head(t.Context())
	if _, err := s.Commit(t.Context(), demo, head, []memory.Change{{Op: memory.OpPut, Path: "c.md", Data: []byte(note("c", "C", "one"))}}, memory.Meta{Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	// Only a merging store writes a conflict sibling: this is a legacy one.
	res, err := legacyOf(s).Commit(t.Context(), demo, head, []memory.Change{{Op: memory.OpPut, Path: "c.md", Data: []byte(note("c", "C", "two"))}}, memory.Meta{Session: "s2"})
	if err != nil || len(res.Siblings) != 1 {
		t.Fatalf("sibling: %+v %v", res, err)
	}
	return res.Siblings[0], res.Revision
}

func TestGuards(t *testing.T) {
	t.Parallel()
	ev := []dreamer.Ref{{ID: "e:0"}}
	mk := func(p, body string) dreamer.Op {
		return dreamer.Op{Kind: dreamer.OpCreate, Path: p, Content: note(strings.TrimSuffix(p, ".md"), "New", body)}
	}
	const sib, rev = "<sibling>", "<rev>"
	cases := []struct {
		name     string
		guards   dreamer.Guards
		ops      []dreamer.Op
		accepted int
		reason   string
	}{
		{"create", dreamer.Guards{}, []dreamer.Op{mk("new.md", "x")}, 1, ""},
		{"fabricated evidence", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpCreate, Path: "n.md", Content: note("n", "N", "x"), Evidence: []dreamer.Ref{{ID: "e:99"}}}}, 0, "cites unknown evidence"},
		{"quote not in evidence", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "keep.md", Evidence: []dreamer.Ref{{ID: "e:0", Quote: "invented"}}}}, 0, "quote not found"},
		{"quote in evidence", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "spare.md", Evidence: []dreamer.Ref{{ID: "e:0", Quote: "keep note is obsolete"}}}}, 1, ""},
		{"delete without evidence", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "keep.md"}}, 0, "cites no evidence"},
		{"delete citing a note", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "link.md", Evidence: []dreamer.Ref{{ID: "memory:keep.md", Quote: "line two"}}}}, 1, ""},
		{"delete breaking a link", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "keep.md", Evidence: ev}}, 0, "dangling-link"},
		{"big rewrite without evidence", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpUpdate, Path: "keep.md", Content: note("keep", "Kept", "only this")}}, 0, "cites no evidence"},
		{"small edit without evidence", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpUpdate, Path: "keep.md", Content: note("keep", "Kept", "line one\nline two\nline three\nline four\nline five")}}, 1, ""},
		{"pinned", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpUpdate, Path: "pin.md", Content: "x\n", Evidence: ev}}, 0, "pinned or protected"},
		{"flag pinned", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpFlag, Path: "pin.md", Flag: "stale"}}, 1, ""},
		{"policy file glob", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "policies/law.md", Evidence: ev}}, 0, "pinned or protected"},
		{"protected option", dreamer.Guards{Protected: []string{"sp*.md"}}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "spare.md", Evidence: ev}}, 0, "pinned or protected"},
		{"secret", dreamer.Guards{}, []dreamer.Op{mk("s.md", "key ghp_"+strings.Repeat("Z9y8", 9))}, 0, "secret"},
		{"index file", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpCreate, Path: "MEMORY.md", Content: "x"}}, 0, "generated index"},
		{"hidden", dreamer.Guards{}, []dreamer.Op{mk(".h.md", "x")}, 0, "reserved or hidden"},
		{"policy dir", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpUpdate, Path: ".memory/policy.json", Content: "{}"}}, 0, "reserved or hidden"},
		{"traversal", dreamer.Guards{}, []dreamer.Op{mk("../x.md", "x")}, 0, "reserved or hidden"},
		{"too deep", dreamer.Guards{}, []dreamer.Op{mk("a/b/c/d/e/f.md", "x")}, 0, "deeper than"},
		{"extension", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpCreate, Path: "run.sh", Content: "x"}}, 0, "extension"},
		{"new sibling name", dreamer.Guards{}, []dreamer.Op{mk("x~y.md", "x")}, 0, "conflict sibling form"},
		{"fold sibling", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpMerge, Path: "c.md", From: []string{"c.md", sib}, Content: note("c", "C", "one two"), Evidence: []dreamer.Ref{{ID: "memory:" + sib}, {ID: "revision:" + rev}}}}, 1, ""},
		{"fold sibling without the revision", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpMerge, Path: "c.md", From: []string{"c.md", sib}, Content: note("c", "C", "one two"), Evidence: []dreamer.Ref{{ID: "memory:" + sib}, {ID: "e:0"}}}}, 0, "must cite the revision"},
		{"delete citing only itself", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "spare.md", Evidence: []dreamer.Ref{{ID: "memory:spare.md"}}}}, 0, "other than the notes it changes"},
		{"delete quoting only itself", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "spare.md", Evidence: []dreamer.Ref{{ID: "memory:spare.md", Quote: "unused"}}}}, 0, "other than the notes it changes"},
		{"merge citing only its sources", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpMerge, Path: "keep.md", From: []string{"keep.md", "spare.md"}, Content: note("keep", "Kept", "line one"), Evidence: []dreamer.Ref{{ID: "memory:keep.md"}, {ID: "memory:spare.md"}}}}, 0, "other than the notes it changes"},
		{"big rewrite citing only itself", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpUpdate, Path: "keep.md", Content: note("keep", "Kept", "new"), Evidence: []dreamer.Ref{{ID: "memory:keep.md"}}}}, 0, "other than the notes it changes"},
		{"fold sibling without citing it", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: sib, Evidence: ev}}, 0, "must cite it"},
		{"no sibling folding", dreamer.Guards{NoSiblingFolding: true}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: sib, Evidence: []dreamer.Ref{{ID: "memory:" + sib}}}}, 0, "may not be removed"},
		{"duplicate name", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpCreate, Path: "dup.md", Content: note("keep", "Dup", "x")}}, 0, "duplicate-name"},
		{"dangling link", dreamer.Guards{}, []dreamer.Op{mk("d.md", "see [[nowhere]]")}, 0, "dangling-link"},
		{"invalid frontmatter", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpCreate, Path: "bad.md", Content: "---\nname: [unclosed\n---\nx\n"}}, 0, "not a valid note"},
		{"not utf-8", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpCreate, Path: "b.txt", Content: "a\xffb"}}, 0, "not UTF-8"},
		{"too large", dreamer.Guards{NoteBytes: 10}, []dreamer.Op{mk("big.md", strings.Repeat("x", 20))}, 0, "over 10 bytes"},
		{"unknown kind", dreamer.Guards{}, []dreamer.Op{{Kind: "explode", Path: "keep.md"}}, 0, "unknown op kind"},
		{"create existing", dreamer.Guards{}, []dreamer.Op{mk("keep.md", "x")}, 0, "exists"},
		{"move", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpMove, Path: "moved/keep.md", From: []string{"keep.md"}, Evidence: ev}}, 1, ""},
		{"move without source", dreamer.Guards{}, []dreamer.Op{{Kind: dreamer.OpMove, Path: "m.md", Evidence: ev}}, 0, "exactly one source"},
		{"ops cap", dreamer.Guards{MaxOps: 1}, []dreamer.Op{mk("a.md", "x"), mk("b.md", "y")}, 0, "proposal over a cap: more than 1 ops"},
		{"ops cap partial", dreamer.Guards{MaxOps: 1, Partial: true}, []dreamer.Op{mk("a.md", "x"), mk("b.md", "y")}, 1, "more than 1 ops"},
		{"deletes cap", dreamer.Guards{MaxDeletes: 1}, []dreamer.Op{{Kind: dreamer.OpDelete, Path: "spare.md", Evidence: ev}, {Kind: dreamer.OpDelete, Path: "link.md", Evidence: ev}}, 0, "more than 1 deletes"},
		{"new notes cap", dreamer.Guards{MaxNewNotes: 1, Partial: true}, []dreamer.Op{mk("a.md", "x"), mk("b.md", "y")}, 1, "more than 1 new notes"},
		{"bytes cap", dreamer.Guards{MaxChangedBytes: 10}, []dreamer.Op{mk("a.md", "x")}, 0, "changed bytes"},
		{"caps off", dreamer.Guards{MaxOps: -1, MaxNewNotes: -1, MaxChangedBytes: -1}, []dreamer.Op{mk("a.md", "x"), mk("b.md", "y")}, 2, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			sibling, srev := guardBase(t, s)
			ops := make([]dreamer.Op, len(c.ops))
			for i, op := range c.ops {
				op.Path = strings.ReplaceAll(op.Path, sib, sibling)
				for j := range op.From {
					op.From = append([]string(nil), op.From...)
					op.From[j] = strings.ReplaceAll(op.From[j], sib, sibling)
				}
				refs := append([]dreamer.Ref(nil), op.Evidence...)
				for j := range refs {
					refs[j].ID = strings.ReplaceAll(strings.ReplaceAll(refs[j].ID, sib, sibling), rev, srev)
				}
				op.Evidence = refs
				ops[i] = op
			}
			b := dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: ops}})
			d := newDreamer(t, s, b, dreamer.WithGuards(c.guards),
				dreamer.WithSources(dreamer.StaticSource("e", dreamer.Evidence{Text: "the keep note is obsolete"})))
			p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Accepted) != c.accepted {
				t.Fatalf("accepted %d, want %d; rejected %+v", len(p.Accepted), c.accepted, p.Rejected)
			}
			if c.reason == "" {
				if len(p.Rejected) != 0 {
					t.Fatalf("rejected %+v", p.Rejected)
				}
				return
			}
			for _, r := range p.Rejected {
				if strings.Contains(r.Reason, c.reason) {
					return
				}
			}
			t.Fatalf("no rejection with %q: %+v", c.reason, p.Rejected)
		})
	}
}

func TestReviewer(t *testing.T) {
	t.Parallel()
	ops := []dreamer.Op{
		{Kind: dreamer.OpDelete, Path: "spare.md", Evidence: []dreamer.Ref{{ID: "memory:link.md"}}},
		{Kind: dreamer.OpCreate, Path: "n.md", Content: note("n", "N", "x")},
	}
	s := newStore(t)
	guardBase(t, s)
	var seen []string
	rev := func(_ context.Context, op dreamer.Op) (bool, string, error) {
		seen = append(seen, string(op.Kind)+" "+op.Path)
		return false, "not convinced", nil
	}
	d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: ops}}), dreamer.WithReviewer(rev))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "delete spare.md" || len(p.Accepted) != 1 || p.Rejected[0].Reason != "reviewer: not convinced" {
		t.Fatalf("seen %v, proposal %+v", seen, p)
	}
	boom := errors.New("scorer down")
	s2 := newStore(t)
	guardBase(t, s2)
	d2 := newDreamer(t, s2, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: ops}}),
		dreamer.WithReviewer(func(context.Context, dreamer.Op) (bool, string, error) { return false, "", boom }))
	if _, err := d2.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, boom) {
		t.Fatalf("reviewer error: %v", err)
	}
}
