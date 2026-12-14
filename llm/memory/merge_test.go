package memory_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
)

func newStore(tb testing.TB, opts ...memory.Option) *memory.Store {
	tb.Helper()
	m := memory.NewMemory()
	st, err := memory.New(m, m, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

var demo = memory.MustParseScope("project/demo")

func put(p, data string) memory.Change {
	return memory.Change{Op: memory.OpPut, Path: p, Data: []byte(data)}
}

func del(p string) memory.Change { return memory.Change{Op: memory.OpDelete, Path: p} }

func commit(tb testing.TB, st *memory.Store, base string, ch ...memory.Change) *memory.Result {
	tb.Helper()
	r, err := st.Commit(tb.Context(), demo, base, ch, memory.Meta{Session: "ses-b", Key: ""})
	if err != nil {
		tb.Fatalf("Commit: %v", err)
	}
	return r
}

func files(tb testing.TB, st *memory.Store) map[string]string {
	tb.Helper()
	c := st.Collection(demo)
	snap, err := c.Snapshot(tb.Context(), "")
	if err != nil {
		tb.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range snap.Files {
		d, err := c.ReadFile(tb.Context(), "", f.Path)
		if err != nil {
			tb.Fatal(err)
		}
		out[f.Path] = string(d)
	}
	return out
}

// TestMergeRules covers every row of the merge table: the base revision
// holds base, main moves with mainCh, then the session commits sesCh made
// from base.
func TestMergeRules(t *testing.T) {
	t.Parallel()
	const note = "---\nname: n\ntags: [a, b]\ntype: user\n---\nline 1\nline 2\nline 3\nline 4\nline 5\n"
	tests := []struct {
		name   string
		base   []memory.Change
		mainCh []memory.Change
		sesCh  []memory.Change
		want   map[string]string
		kinds  []string
	}{
		{
			name: "only session changed", base: []memory.Change{put("a.md", "a\n")},
			mainCh: []memory.Change{put("other.md", "o\n")}, sesCh: []memory.Change{put("a.md", "A\n")},
			want: map[string]string{"a.md": "A\n", "other.md": "o\n"},
		},
		{
			name: "only main changed", base: []memory.Change{put("a.md", "a\n"), put("b.md", "b\n")},
			mainCh: []memory.Change{put("a.md", "A\n")}, sesCh: []memory.Change{put("b.md", "B\n")},
			want: map[string]string{"a.md": "A\n", "b.md": "B\n"},
		},
		{
			name: "same change", base: []memory.Change{put("a.md", "a\n")},
			mainCh: []memory.Change{put("a.md", "same\n")}, sesCh: []memory.Change{put("a.md", "same\n")},
			want: map[string]string{"a.md": "same\n"},
		},
		{
			name: "both edited, clean", base: []memory.Change{put("n.md", note)},
			mainCh: []memory.Change{put("n.md", strings.Replace(note, "line 1", "LINE 1", 1))},
			sesCh:  []memory.Change{put("n.md", strings.Replace(note, "line 5", "LINE 5", 1))},
			want:   map[string]string{"n.md": strings.Replace(strings.Replace(note, "line 1", "LINE 1", 1), "line 5", "LINE 5", 1)},
			kinds:  []string{memory.MergeClean},
		},
		{
			name: "both edited, overlapping", base: []memory.Change{put("n.md", note)},
			mainCh: []memory.Change{put("n.md", strings.Replace(note, "line 3", "main 3", 1))},
			sesCh:  []memory.Change{put("n.md", strings.Replace(note, "line 3", "ses 3", 1))},
			want: map[string]string{
				"n.md":       strings.Replace(note, "line 3", "main 3", 1),
				"n~ses-b.md": strings.Replace(strings.Replace(note, "line 3", "ses 3", 1), "type: user\n", "type: user\nconflict: n.md\n", 1),
			},
			kinds: []string{memory.MergeSibling},
		},
		{
			name: "deleted on main, edited here", base: []memory.Change{put("a.md", "a\n")},
			mainCh: []memory.Change{del("a.md")}, sesCh: []memory.Change{put("a.md", "edited\n")},
			want:  map[string]string{"a.md": "edited\n"},
			kinds: []string{memory.MergeEditBeatsDelete},
		},
		{
			name: "edited on main, deleted here", base: []memory.Change{put("a.md", "a\n")},
			mainCh: []memory.Change{put("a.md", "edited\n")}, sesCh: []memory.Change{del("a.md")},
			want:  map[string]string{"a.md": "edited\n"},
			kinds: []string{memory.MergeKeptEdit},
		},
		{
			name: "both deleted", base: []memory.Change{put("a.md", "a\n"), put("k.md", "k\n")},
			mainCh: []memory.Change{del("a.md")}, sesCh: []memory.Change{del("a.md")},
			want: map[string]string{"k.md": "k\n"},
		},
		{
			name: "both created, same", base: []memory.Change{put("k.md", "k\n")},
			mainCh: []memory.Change{put("new.md", "x\n")}, sesCh: []memory.Change{put("new.md", "x\n")},
			want: map[string]string{"k.md": "k\n", "new.md": "x\n"},
		},
		{
			name: "both created, different", base: []memory.Change{put("k.md", "k\n")},
			mainCh: []memory.Change{put("new.txt", "main\n")}, sesCh: []memory.Change{put("new.txt", "ses\n")},
			want:  map[string]string{"k.md": "k\n", "new.txt": "main\n", "new~ses-b.txt": "ses\n"},
			kinds: []string{memory.MergeSibling},
		},
		{
			name: "frontmatter scalars and tags", base: []memory.Change{put("n.md", note)},
			mainCh: []memory.Change{put("n.md", strings.Replace(strings.Replace(note, "type: user", "type: project", 1), "tags: [a, b]", "tags: [a, b, m]", 1))},
			sesCh:  []memory.Change{put("n.md", strings.Replace(strings.Replace(note, "type: user", "type: feedback", 1), "tags: [a, b]", "tags: [b, s]", 1))},
			want:   map[string]string{"n.md": strings.Replace(strings.Replace(note, "type: user", "type: feedback", 1), "tags: [a, b]", "tags: [b, m, s]", 1)},
			kinds:  []string{memory.MergeClean, memory.MergeFrontmatter},
		},
		{
			name: "frontmatter key added on both sides", base: []memory.Change{put("n.md", "---\nname: n\n---\nbody\n")},
			mainCh: []memory.Change{put("n.md", "---\nname: n\ntype: user\n---\nbody\n")},
			sesCh:  []memory.Change{put("n.md", "---\nname: n\npinned: true\n---\nbody\n")},
			want:   map[string]string{"n.md": "---\nname: n\ntype: user\npinned: true\n---\nbody\n"},
			kinds:  []string{memory.MergeClean},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := newStore(t)
			base := commit(t, st, "", tt.base...).Revision
			mainHead := commit(t, st, base, tt.mainCh...).Revision
			res := commit(t, st, base, tt.sesCh...)
			if got := files(t, st); !mapsEqual(got, tt.want) {
				t.Fatalf("files = %q\nwant %q", got, tt.want)
			}
			var kinds []string
			for _, e := range res.Events {
				kinds = append(kinds, e.Kind)
			}
			if !slices.Equal(kinds, tt.kinds) {
				t.Fatalf("events = %+v, want kinds %v", res.Events, tt.kinds)
			}
			if !res.Merged && res.Revision != mainHead {
				t.Fatal("a new revision with Merged = false")
			}
		})
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestMergeRecord(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	base := commit(t, st, "", put("n.md", "---\ntype: user\n---\nx\n")).Revision
	commit(t, st, base, put("n.md", "---\ntype: project\n---\nx\n"))
	res := commit(t, st, base, put("n.md", "---\ntype: insight\n---\nx\n"))
	rev, err := st.Collection(demo).Revision(t.Context(), res.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Merge == nil || rev.Base != base || len(rev.Merge.Events) != 2 || rev.Merge.Events[1].Old != "project" {
		t.Fatalf("revision merge record = %+v", rev.Merge)
	}
}

func TestChangeBaseOverride(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	r1 := commit(t, st, "", put("a.md", "1\n2\n3\n4\n5\n"))
	// The session committed X (line 1 changed), main merged it with its own
	// change, and the session kept editing X: its next change names X as
	// its merge base.
	x := "ONE\n2\n3\n4\n5\n"
	r2 := commit(t, st, r1.Revision, put("a.md", x))
	r3 := commit(t, st, r2.Revision, put("a.md", "ONE\n2\n3\n4\nFIVE\n"))
	xs := memory.Change{Op: memory.OpPut, Path: "a.md", Data: []byte("ONE\n2\nTHREE\n4\n5\n"), Base: hexSum(x)}
	if _, err := st.Commit(t.Context(), demo, r3.Revision, []memory.Change{xs}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	if got := files(t, st)["a.md"]; got != "ONE\n2\nTHREE\n4\nFIVE\n" {
		t.Fatalf("a.md = %q", got)
	}
	if _, err := st.Commit(t.Context(), demo, "", []memory.Change{{Op: memory.OpPut, Path: "b.md", Base: "zz"}}, memory.Meta{}); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("bad change base: %v", err)
	}
}
