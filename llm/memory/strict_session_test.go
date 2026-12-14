package memory_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// strictDirStore is a Dir-backed store that rejects stale writes.
func strictDirStore(tb testing.TB) *memory.Store {
	tb.Helper()
	d := newDir(tb)
	st, err := memory.New(d, d, memory.WithRetries(1000), memory.WithRejectStale())
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

// TestStrictSessionConflict: two sessions edit one note. The second to commit is
// rejected, its folder is left alone and no sibling is written; it reads the
// current version, redoes its change, resolves and commits.
func TestStrictSessionConflict(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := strictDirStore(t)
	if _, err := st.Commit(ctx, role, "", []memory.Change{put("n.md", "fact\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	s1, err := st.OpenSession(ctx, spec(t, "one"))
	if err != nil {
		t.Fatal(err)
	}
	s2, err := st.OpenSession(ctx, spec(t, "two"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s1.Path(role), "n.md"), "fact from one\n")
	writeFile(t, filepath.Join(s2.Path(role), "n.md"), "fact from two\n")
	writeFile(t, filepath.Join(s2.Path(role), "other.md"), "other\n")
	if _, err := s1.Commit(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	_, err = s2.Commit(ctx, "c")
	ce, ok := errors.AsType[*memory.ConflictError](err)
	if !errors.Is(err, memory.ErrConflict) || !ok || len(ce.Conflicts) != 1 || ce.Conflicts[0].Path != "n.md" || ce.Conflicts[0].Version != hexSum("fact from one\n") {
		t.Fatalf("Commit = %v, want a conflict on n.md", err)
	}
	if got := readFile(t, filepath.Join(s2.Path(role), "n.md")); got != "fact from two\n" {
		t.Fatalf("n.md in session two = %q", got)
	}
	if got := files2(t, st, role); len(got) != 1 || got["n.md"] != "fact from one\n" {
		t.Fatalf("a rejected commit left %q", got)
	}
	// Retrying without resolving conflicts again.
	if _, err := s2.Commit(ctx, "again"); !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("second try: %v", err)
	}
	theirs, err := s2.ReadHead(ctx, role, "n.md")
	if err != nil || theirs.Body != "fact from one\n" {
		t.Fatalf("ReadHead = %+v, %v", theirs, err)
	}
	writeFile(t, filepath.Join(s2.Path(role), "n.md"), "fact from one and two\n")
	if err := s2.Resolve(ctx, role, "n.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Commit(ctx, "fold"); err != nil {
		t.Fatal(err)
	}
	if err := s1.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(s1.Path(role), "n.md")); got != "fact from one and two\n" {
		t.Fatalf("session one after refresh = %q", got)
	}
	for p := range files2(t, st, role) {
		if strings.Contains(p, "~") {
			t.Fatalf("sibling %s", p)
		}
	}
}

func TestStrictConcurrentFolderSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := strictDirStore(t)
	if _, err := st.Commit(ctx, role, "", []memory.Change{put("shared.md", "# Shared\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			sp := spec(t, fmt.Sprintf("w%d", i))
			sp.Mounts = sp.Mounts[:1]
			s, err := st.OpenSession(ctx, sp)
			if err != nil {
				t.Error(err)
				return
			}
			for j := range 3 {
				p := filepath.Join(s.Path(role), "shared.md")
				b, err := os.ReadFile(p)
				if err != nil {
					t.Error(err)
					return
				}
				if err := os.WriteFile(p, fmt.Appendf(b, "w%d-%d\n", i, j), 0o600); err != nil { //nolint:gosec // G703: p is in the test's temporary folder
					t.Error(err)
					return
				}
				if err := os.WriteFile(filepath.Join(s.Path(role), fmt.Sprintf("w%d-%d.md", i, j)), []byte("own\n"), 0o600); err != nil {
					t.Error(err)
					return
				}
				// A rejected commit means another session's commit landed:
				// re-read the head, redo the line on it and retry.
				for range n * 3 {
					_, err := s.Commit(ctx, "loop")
					if err == nil {
						break
					}
					if !errors.Is(err, memory.ErrConflict) {
						t.Error(err)
						return
					}
					cur, err := s.ReadHead(ctx, role, "shared.md")
					if err != nil {
						t.Error(err)
						return
					}
					cur.Body += fmt.Sprintf("w%d-%d\n", i, j)
					if err := s.Write(role, cur); err != nil {
						t.Error(err)
						return
					}
					if err := s.Resolve(ctx, role, "shared.md"); err != nil {
						t.Error(err)
						return
					}
				}
			}
			if err := s.Close(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got := files2(t, st, role)
	var shared strings.Builder
	for p, d := range got {
		if strings.HasPrefix(p, "shared") {
			shared.WriteString(d)
		}
	}
	for i := range n {
		for j := range 3 {
			if _, ok := got[fmt.Sprintf("w%d-%d.md", i, j)]; !ok {
				t.Errorf("w%d-%d.md missing", i, j)
			}
			if !strings.Contains(shared.String(), fmt.Sprintf("w%d-%d\n", i, j)) {
				t.Errorf("line w%d-%d lost", i, j)
			}
		}
	}
}

// TestStrictBaseGoneDeletes: maintenance removed the base revision a delete was
// made from. A session still applies its delete (it sends the content it
// deleted as the change's base); a bare Store.Commit without a base cannot
// tell whether the file changed, so it conflicts instead of dropping the
// delete silently.
func TestStrictBaseGoneDeletes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := memory.NewMemory()
	st, err := memory.New(m, m, memory.WithRejectStale())
	if err != nil {
		t.Fatal(err)
	}
	r0 := commit(t, st, "", put("a.md", "a\n"), put("b.md", "b\n"), put("c.md", "1\n"))
	repo := &switchRepo{Repository: st}
	s, err := memory.OpenSession(ctx, repo, memory.SessionSpec{ID: "stale", Mounts: []memory.Mount{{Scope: demo, Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(demo, "a.md"); err != nil {
		t.Fatal(err)
	}
	head := r0.Revision
	for i := range 3 {
		head = commit(t, st, head, put("c.md", strconv.Itoa(i)+"\n")).Revision
	}
	for range 2 { // the first run marks, the second deletes
		if _, err := st.Collection(demo).Maintain(ctx, memory.Retention{KeepRevisions: 1, Grace: -1}); err != nil {
			t.Fatal(err)
		}
	}
	fresh, err := memory.New(m, m, memory.WithRejectStale()) // no cached revisions
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Collection(demo).Revision(ctx, r0.Revision); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("base revision still there: %v", err)
	}
	repo.Repository = fresh
	if _, err := s.Commit(ctx, "drop a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := files(t, st)["a.md"]; ok {
		t.Fatal("the session's delete was dropped")
	}
	_, err = fresh.Commit(ctx, demo, r0.Revision, []memory.Change{del("b.md")}, memory.Meta{})
	ce, ok := errors.AsType[*memory.ConflictError](err)
	if !errors.Is(err, memory.ErrConflict) || !ok || len(ce.Conflicts) != 1 || ce.Conflicts[0].Version != hexSum("b\n") {
		t.Fatalf("delete without a base: %v", err)
	}
	if files(t, st)["b.md"] != "b\n" {
		t.Fatal("b.md deleted without a base to check it against")
	}
	// With the version it was read at, the delete goes through.
	if _, err := fresh.Commit(ctx, demo, r0.Revision, []memory.Change{{Op: memory.OpDelete, Path: "b.md", Base: ce.Conflicts[0].Version}}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := files(t, st)["b.md"]; ok {
		t.Fatal("b.md not deleted")
	}
}
