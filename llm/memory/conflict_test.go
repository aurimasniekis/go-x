package memory_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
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

// TestStaleWrites covers every row of the conflict table: the base revision
// holds base, main moves with mainCh, then the writer commits sesCh made
// from base. A conflict rejects the whole commit; nothing is merged and no
// sibling is written.
func TestStaleWrites(t *testing.T) {
	t.Parallel()
	const note = "---\nname: n\ntags: [a, b]\n---\nline 1\nline 2\nline 3\nline 4\nline 5\n"
	tests := []struct {
		name     string
		base     []memory.Change
		mainCh   []memory.Change
		sesCh    []memory.Change
		want     map[string]string // files afterwards
		conflict map[string]string // path → current version, nil when it applies
	}{
		{
			name: "only the writer changed", base: []memory.Change{put("a.md", "a\n")},
			mainCh: []memory.Change{put("other.md", "o\n")}, sesCh: []memory.Change{put("a.md", "A\n")},
			want: map[string]string{"a.md": "A\n", "other.md": "o\n"},
		},
		{
			name: "main changed another file", base: []memory.Change{put("a.md", "a\n"), put("b.md", "b\n")},
			mainCh: []memory.Change{put("a.md", "A\n")}, sesCh: []memory.Change{put("b.md", "B\n")},
			want: map[string]string{"a.md": "A\n", "b.md": "B\n"},
		},
		{
			name: "same result", base: []memory.Change{put("a.md", "a\n")},
			mainCh: []memory.Change{put("a.md", "same\n")}, sesCh: []memory.Change{put("a.md", "same\n")},
			want: map[string]string{"a.md": "same\n"},
		},
		{
			name: "both edited, far apart", base: []memory.Change{put("n.md", note)},
			mainCh:   []memory.Change{put("n.md", strings.Replace(note, "line 1", "LINE 1", 1))},
			sesCh:    []memory.Change{put("n.md", strings.Replace(note, "line 5", "LINE 5", 1))},
			want:     map[string]string{"n.md": strings.Replace(note, "line 1", "LINE 1", 1)},
			conflict: map[string]string{"n.md": hexSum(strings.Replace(note, "line 1", "LINE 1", 1))},
		},
		{
			name: "both edited, overlapping", base: []memory.Change{put("n.md", note)},
			mainCh:   []memory.Change{put("n.md", strings.Replace(note, "line 3", "main 3", 1))},
			sesCh:    []memory.Change{put("n.md", strings.Replace(note, "line 3", "ses 3", 1))},
			want:     map[string]string{"n.md": strings.Replace(note, "line 3", "main 3", 1)},
			conflict: map[string]string{"n.md": hexSum(strings.Replace(note, "line 3", "main 3", 1))},
		},
		{
			name: "deleted on main, edited here", base: []memory.Change{put("a.md", "a\n")},
			mainCh: []memory.Change{del("a.md")}, sesCh: []memory.Change{put("a.md", "edited\n")},
			want:     map[string]string{},
			conflict: map[string]string{"a.md": memory.Absent},
		},
		{
			name: "edited on main, deleted here", base: []memory.Change{put("a.md", "a\n")},
			mainCh: []memory.Change{put("a.md", "edited\n")}, sesCh: []memory.Change{del("a.md")},
			want:     map[string]string{"a.md": "edited\n"},
			conflict: map[string]string{"a.md": hexSum("edited\n")},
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
			want:     map[string]string{"k.md": "k\n", "new.txt": "main\n"},
			conflict: map[string]string{"new.txt": hexSum("main\n")},
		},
		{
			name: "one stale path rejects the whole commit", base: []memory.Change{put("a.md", "a\n"), put("b.md", "b\n")},
			mainCh: []memory.Change{put("a.md", "A\n")}, sesCh: []memory.Change{put("a.md", "mine\n"), put("b.md", "B\n"), put("c.md", "c\n")},
			want:     map[string]string{"a.md": "A\n", "b.md": "b\n"},
			conflict: map[string]string{"a.md": hexSum("A\n")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := newStore(t)
			base := commit(t, st, "", tt.base...).Revision
			head := commit(t, st, base, tt.mainCh...).Revision
			res, err := st.Commit(t.Context(), demo, base, tt.sesCh, memory.Meta{Session: "ses-b"})
			if got := files(t, st); !mapsEqual(got, tt.want) {
				t.Fatalf("files = %q\nwant %q (err %v)", got, tt.want, err)
			}
			if tt.conflict == nil {
				if err != nil {
					t.Fatal(err)
				}
				if !res.Merged && res.Revision != head {
					t.Fatal("a new revision with Merged = false")
				}
				return
			}
			ce, ok := errors.AsType[*memory.ConflictError](err)
			if !errors.Is(err, memory.ErrConflict) || !ok {
				t.Fatalf("Commit = %v, want a *ConflictError", err)
			}
			if ce.Revision != head {
				t.Fatalf("conflict revision = %q, want the head %q", ce.Revision, head)
			}
			got := map[string]string{}
			for _, c := range ce.Conflicts {
				got[c.Path] = c.Version
			}
			if len(got) != len(tt.conflict) {
				t.Fatalf("conflicts = %+v, want %v", ce.Conflicts, tt.conflict)
			}
			for p, v := range tt.conflict {
				if got[p] != v {
					t.Fatalf("conflict %s = %q, want %q", p, got[p], v)
				}
			}
			for p := range files(t, st) {
				if strings.Contains(p, "~") {
					t.Fatalf("sibling %s written", p)
				}
			}
		})
	}
}

// TestRetryAfterConflict: the error carries the current version; the
// writer re-reads, redoes its change on top and commits with that version.
func TestRetryAfterConflict(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	r0 := commit(t, st, "", put("n.md", "1\n"))
	commit(t, st, r0.Revision, put("n.md", "1\n2\n"))
	_, err := st.Commit(ctx, demo, r0.Revision, []memory.Change{put("n.md", "1\n3\n")}, memory.Meta{})
	ce, ok := errors.AsType[*memory.ConflictError](err)
	if !errors.Is(err, memory.ErrConflict) || !ok {
		t.Fatalf("stale commit: %v", err)
	}
	c := st.Collection(demo)
	cur, err := c.ReadFile(ctx, ce.Revision, "n.md")
	if err != nil || hexSum(string(cur)) != ce.Conflicts[0].Version {
		t.Fatalf("current = %q, %v; version %q", cur, err, ce.Conflicts[0].Version)
	}
	// Redo on top of the current content, based on the revision in the error.
	res, err := st.Commit(ctx, demo, ce.Revision, []memory.Change{put("n.md", string(cur)+"3\n")}, memory.Meta{})
	if err != nil || res.Merged {
		t.Fatalf("retry = %+v, %v", res, err)
	}
	if got := files(t, st)["n.md"]; got != "1\n2\n3\n" {
		t.Fatalf("n.md = %q", got)
	}
	// An explicit Base works from an older revision too.
	ch := memory.Change{Op: memory.OpPut, Path: "n.md", Data: []byte("final\n"), Base: hexSum("1\n2\n3\n")}
	if _, err := st.Commit(ctx, demo, r0.Revision, []memory.Change{ch}, memory.Meta{}); err != nil {
		t.Fatalf("commit with a Base: %v", err)
	}
	ch.Data = []byte("other\n")
	ch.Base = hexSum("1\n")
	if _, err := st.Commit(ctx, demo, r0.Revision, []memory.Change{ch}, memory.Meta{}); !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("commit with a stale Base: %v", err)
	}
	ch.Base = memory.Absent
	if _, err := st.Commit(ctx, demo, "", []memory.Change{ch}, memory.Meta{}); !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("creating an existing note: %v", err)
	}
	ch.Base = "zz"
	if _, err := st.Commit(ctx, demo, "", []memory.Change{ch}, memory.Meta{}); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("bad change base: %v", err)
	}
}

// TestTwoWritersFromOneBase: concurrent writers all based on one revision
// of one note: exactly one wins, the others get ErrConflict, and no sibling
// is created.
func TestTwoWritersFromOneBase(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	r0 := commit(t, st, "", put("n.md", "base\n"))
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = st.Commit(t.Context(), demo, r0.Revision, []memory.Change{put("n.md", "writer "+string(rune('a'+i))+"\n")}, memory.Meta{Session: "w"})
		})
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, memory.ErrConflict):
			t.Fatalf("loser got %v, want ErrConflict", err)
		}
	}
	if got := files(t, st); won != 1 || len(got) != 1 {
		t.Fatalf("%d writers won, files %q", won, got)
	}
}

func TestMergeRecord(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	base := commit(t, st, "", put("a.md", "a\n")).Revision
	commit(t, st, base, put("b.md", "b\n"))
	res := commit(t, st, base, put("c.md", "c\n"))
	rev, err := st.Collection(demo).Revision(t.Context(), res.Revision)
	if err != nil || !res.Merged || rev.Merge == nil || rev.Base != base {
		t.Fatalf("revision = %+v, %v (%+v)", rev, err, res)
	}
}

func TestLegacySiblingsStillListed(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	memory.WriteLegacyFiles(t, st, demo, map[string]string{"n.md": "x\n", "n~old.md": "---\nconflict: n.md\n---\ny\n"})
	conf, err := st.Collection(demo).Conflicts(t.Context())
	if err != nil || len(conf) != 1 || conf[0].Conflict != "n.md" {
		t.Fatalf("Conflicts = %+v, %v", conf, err)
	}
	if _, err := st.Commit(t.Context(), demo, "", []memory.Change{put("m~new.md", "z\n")}, memory.Meta{}); !errors.Is(err, memory.ErrForbiddenPath) {
		t.Fatalf("new sibling-shaped path: %v", err)
	}
	r, err := st.Commit(t.Context(), demo, "", []memory.Change{{Op: memory.OpDelete, Path: "n~old.md", Base: hexSum("---\nconflict: n.md\n---\ny\n")}}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	if conf, _ := st.Collection(demo).Conflicts(t.Context()); len(conf) != 0 || slices.Contains(r.Notes, "x") {
		t.Fatalf("sibling not resolved: %+v", conf)
	}
}
