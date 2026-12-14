package memory_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
)

var (
	role    = memory.MustParseScope("project/demo/role/planner")
	project = memory.MustParseScope("project/demo")
)

func readFile(tb testing.TB, p string) string {
	tb.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		tb.Fatal(err)
	}
	return string(b)
}

func writeFile(tb testing.TB, p, data string) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		tb.Fatal(err)
	}
}

func dirStore(tb testing.TB) *memory.Store {
	tb.Helper()
	d := newDir(tb)
	st, err := memory.New(d, d, memory.WithRetries(1000))
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

func spec(tb testing.TB, id string) memory.SessionSpec {
	tb.Helper()
	base := tb.TempDir()
	return memory.SessionSpec{
		ID: id, Dir: filepath.Join(base, "work"), StateDir: filepath.Join(base, "state"),
		Mounts: []memory.Mount{{Scope: role, Write: true, Name: "role"}, {Scope: project}},
	}
}

func TestSessionFolder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := dirStore(t)
	if _, err := st.Commit(ctx, role, "", []memory.Change{put("a.md", "---\ndescription: alpha\n---\nA\n"), put("old.md", "old\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commit(ctx, project, "", []memory.Change{put("p.md", "project fact\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	sp := spec(t, "ses-1")
	s, err := st.OpenSession(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	rdir, pdir := s.Path(role), s.Path(project)
	if rdir != filepath.Join(sp.Dir, "role") || pdir != filepath.Join(sp.Dir, "project.demo") {
		t.Fatalf("paths %s %s", rdir, pdir)
	}
	if got := readFile(t, filepath.Join(rdir, "a.md")); got != "---\ndescription: alpha\n---\nA\n" {
		t.Fatalf("a.md = %q", got)
	}
	if !strings.Contains(readFile(t, filepath.Join(rdir, memory.IndexFile)), "- [a](a.md) — alpha") {
		t.Fatal("index file lacks a.md")
	}
	info, err := os.Stat(filepath.Join(pdir, "p.md"))
	if err != nil || info.Mode().Perm() != 0o400 {
		t.Fatalf("read-only file mode %v, %v", info.Mode(), err)
	}
	// The agent edits plain files.
	writeFile(t, filepath.Join(rdir, "a.md"), "---\ndescription: alpha\n---\nA2\n")
	writeFile(t, filepath.Join(rdir, "sub", "new.md"), "new\n")
	writeFile(t, filepath.Join(rdir, ".claude", "settings.json"), "{}")
	writeFile(t, filepath.Join(rdir, ".scratch.md"), "ignored")
	if err := os.Remove(filepath.Join(rdir, memory.IndexFile)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(rdir, memory.IndexFile), "edited index")
	if err := os.Remove(filepath.Join(rdir, "old.md")); err != nil {
		t.Fatal(err)
	}
	res, err := s.Commit(ctx, "idle")
	if err != nil || len(res) != 1 {
		t.Fatalf("Commit = %+v, %v", res, err)
	}
	got := map[string]string{}
	c := st.Collection(role)
	snap, _ := c.Snapshot(ctx, "")
	for _, f := range snap.Files {
		d, _ := c.ReadFile(ctx, "", f.Path)
		got[f.Path] = string(d)
	}
	if !mapsEqual(got, map[string]string{"a.md": "---\ndescription: alpha\n---\nA2\n", "sub/new.md": "new\n"}) {
		t.Fatalf("stored = %q", got)
	}
	if !strings.Contains(readFile(t, filepath.Join(rdir, memory.IndexFile)), "- [new](sub/new.md)") {
		t.Fatal("index file not regenerated")
	}
	// Main moves; Refresh brings untouched files up to date and keeps edits.
	if _, err := st.Commit(ctx, role, res[0].Revision, []memory.Change{put("a.md", "---\ndescription: alpha\n---\nA3\n"), put("z.md", "z\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(rdir, "sub", "new.md"), "new, edited\n")
	if err := os.Chmod(filepath.Join(pdir, "p.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(pdir, "p.md"), "tampered\n")
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(rdir, "a.md")) != "---\ndescription: alpha\n---\nA3\n" || readFile(t, filepath.Join(rdir, "z.md")) != "z\n" {
		t.Fatal("Refresh did not update untouched files")
	}
	if readFile(t, filepath.Join(rdir, "sub", "new.md")) != "new, edited\n" {
		t.Fatal("Refresh overwrote an edit")
	}
	if readFile(t, filepath.Join(pdir, "p.md")) != "project fact\n" {
		t.Fatal("Refresh did not restore the read-only mount")
	}
	if err := s.Write(project, &memory.Note{Path: "x.md"}); !errors.Is(err, memory.ErrReadOnly) {
		t.Fatalf("Write to a read-only mount: %v", err)
	}
	n, err := s.Read(role, "z.md")
	if err != nil || n.Body != "z\n" {
		t.Fatalf("Read = %+v, %v", n, err)
	}
	if err := s.Delete(role, "z.md"); err != nil {
		t.Fatal(err)
	}
	// Harness and hidden files are never committed: Close refuses to
	// delete them with the folder.
	if err := s.Close(ctx); !errors.Is(err, memory.ErrUncommitted) || !strings.Contains(err.Error(), "settings.json") {
		t.Fatalf("Close with a harness file: %v, want ErrUncommitted", err)
	}
	if err := os.RemoveAll(filepath.Join(rdir, ".claude")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(rdir, ".scratch.md"), "agent scratch\n")
	if err := s.Close(ctx); !errors.Is(err, memory.ErrUncommitted) || !strings.Contains(err.Error(), ".scratch.md") {
		t.Fatalf("Close with a hidden file: %v, want ErrUncommitted", err)
	}
	if err := os.Remove(filepath.Join(rdir, ".scratch.md")); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sp.Dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("session folder kept: %v", err)
	}
	if got := files2(t, st, role); got["sub/new.md"] != "new, edited\n" || got["z.md"] != "" {
		t.Fatalf("after Close: %q", got)
	}
}

func files2(tb testing.TB, st *memory.Store, sc memory.Scope) map[string]string {
	tb.Helper()
	c := st.Collection(sc)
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

// TestSessionConflict: two sessions edit one note. The second to commit is
// rejected, its folder is left alone and no sibling is written; it reads the
// current version, redoes its change, resolves and commits.
func TestSessionConflict(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := dirStore(t)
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

func TestSessionRefusesSpecialFiles(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := dirStore(t)
	s, err := st.OpenSession(ctx, spec(t, "special"))
	if err != nil {
		t.Fatal(err)
	}
	dir := s.Path(role)
	outside := filepath.Join(t.TempDir(), "outside.md")
	writeFile(t, outside, "secret outside\n")
	if err := os.Symlink(outside, filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(ctx, "c"); !errors.Is(err, memory.ErrForbiddenPath) {
		t.Fatalf("symlink: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run.md"), []byte("x"), 0o700); err != nil { //nolint:gosec // G306: the test needs an executable file
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "run.md"), 0o700); err != nil { //nolint:gosec // G302: the test needs an executable file
		t.Fatal(err)
	}
	if _, err := s.Commit(ctx, "c"); !errors.Is(err, memory.ErrForbiddenPath) {
		t.Fatalf("executable: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "run.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "big.md"), strings.Repeat("x", memory.DefaultNoteBytes+1))
	if _, err := s.Commit(ctx, "c"); !errors.Is(err, memory.ErrTooLarge) {
		t.Fatalf("big file: %v", err)
	}
	if err := s.Close(ctx); !errors.Is(err, memory.ErrTooLarge) {
		t.Fatalf("Close with an uncommittable file: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("folder removed despite uncommitted changes: %v", err)
	}
}

func TestSessionResume(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := dirStore(t)
	sp := spec(t, "resume")
	s, err := st.OpenSession(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.Path(role), "left.md"), "left behind\n")
	// The process "crashes": s is dropped without Close.
	s2, err := st.OpenSession(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if got := files2(t, st, role)["left.md"]; got != "left behind\n" {
		t.Fatalf("resumed session did not commit: %q", got)
	}
	if err := s2.Close(ctx); err != nil {
		t.Fatal(err)
	}
	other := sp
	other.Mounts = []memory.Mount{{Scope: role, Write: true}}
	if _, err := st.OpenSession(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenSession(ctx, other); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("resume with different mounts: %v", err)
	}
}

// crashAfterCommit commits, then reports a failure, as if the process died
// before recording the result.
type crashAfterCommit struct {
	*memory.Store
	crash bool
}

func (c *crashAfterCommit) Commit(ctx context.Context, sc memory.Scope, base string, ch []memory.Change, m memory.Meta) (*memory.Result, error) {
	r, err := c.Store.Commit(ctx, sc, base, ch, m)
	if err == nil && c.crash {
		c.crash = false
		return nil, errors.New("crash")
	}
	return r, err
}

func TestSessionReplay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := dirStore(t)
	repo := &crashAfterCommit{Store: st, crash: true}
	sp := spec(t, "replay")
	s, err := memory.OpenSession(ctx, repo, sp)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.Path(role), "a.md"), "a\n")
	if _, err := s.Commit(ctx, "c"); err == nil {
		t.Fatal("crash not reported")
	}
	writeFile(t, filepath.Join(s.Path(role), "b.md"), "b\n")
	s2, err := memory.OpenSession(ctx, repo, sp)
	if err != nil {
		t.Fatal(err)
	}
	log, err := st.Collection(role).Log(ctx, "a.md", 0)
	if err != nil || len(log) != 1 {
		t.Fatalf("a.md committed %d times, %v", len(log), err)
	}
	if got := files2(t, st, role); got["a.md"] != "a\n" || got["b.md"] != "b\n" {
		t.Fatalf("after replay: %q", got)
	}
	if err := s2.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestSessionReplayAfterHeadMoved: the crashed commit was applied on top of
// a head that had moved. Resuming must not commit it again; it moves to the
// committed revision and commits only what changed after the crash.
func TestSessionReplayAfterHeadMoved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := dirStore(t)
	base, err := st.Commit(ctx, role, "", []memory.Change{put("a.md", "1\n2\n3\n")}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	repo := &crashAfterCommit{Store: st}
	sp := spec(t, "replay2")
	s, err := memory.OpenSession(ctx, repo, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commit(ctx, role, base.Revision, []memory.Change{put("c.md", "main\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.Path(role), "a.md"), "mine\n2\n3\n")
	repo.crash = true
	if _, err := s.Commit(ctx, "c"); err == nil {
		t.Fatal("crash not reported")
	}
	writeFile(t, filepath.Join(s.Path(role), "b.md"), "b\n")
	s2, err := memory.OpenSession(ctx, repo, sp)
	if err != nil {
		t.Fatal(err)
	}
	got := files2(t, st, role)
	if len(got) != 3 || got["a.md"] != "mine\n2\n3\n" || got["b.md"] != "b\n" || got["c.md"] != "main\n" {
		t.Fatalf("after replay: %q", got)
	}
	if f := readFile(t, filepath.Join(s2.Path(role), "a.md")); f != "mine\n2\n3\n" {
		t.Fatalf("folder a.md after replay = %q", f)
	}
	if err := s2.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

// editDuringCommit changes a session file while the commit is in flight.
type editDuringCommit struct {
	*memory.Store
	edit func()
}

func (e *editDuringCommit) Commit(ctx context.Context, sc memory.Scope, base string, ch []memory.Change, m memory.Meta) (*memory.Result, error) {
	r, err := e.Store.Commit(ctx, sc, base, ch, m)
	if e.edit != nil {
		e.edit()
		e.edit = nil
	}
	return r, err
}

func TestSessionFileChangedDuringCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := dirStore(t)
	base, err := st.Commit(ctx, role, "", []memory.Change{put("n.md", "1\n2\n3\n4\n5\n6\n7\n")}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	repo := &editDuringCommit{Store: st}
	s, err := memory.OpenSession(ctx, repo, spec(t, "racing"))
	if err != nil {
		t.Fatal(err)
	}
	// Main changes another file meanwhile.
	if _, err := st.Commit(ctx, role, base.Revision, []memory.Change{put("x.md", "x\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.Path(role), "n.md")
	writeFile(t, p, "one\n2\n3\n4\n5\n6\n7\n")
	repo.edit = func() { writeFile(t, p, "one\n2\n3\nfour\n5\n6\n7\n") }
	if _, err := s.Commit(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != "one\n2\n3\nfour\n5\n6\n7\n" {
		t.Fatalf("file edited during the commit was overwritten: %q", got)
	}
	if _, err := s.Commit(ctx, "second"); err != nil {
		t.Fatal(err)
	}
	if got := files2(t, st, role)["n.md"]; got != "one\n2\n3\nfour\n5\n6\n7\n" {
		t.Fatalf("committed = %q", got)
	}
	if got := readFile(t, p); got != "one\n2\n3\nfour\n5\n6\n7\n" {
		t.Fatalf("folder after second commit = %q", got)
	}
}

func TestConcurrentFolderSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := dirStore(t)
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

func TestSessionSpecErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	good := []memory.Mount{{Scope: role, Write: true}}
	tests := map[string]memory.SessionSpec{
		"no id":        {Mounts: good},
		"bad id":       {ID: "a/b", Mounts: good},
		"dot id":       {ID: ".a", Mounts: good},
		"no mounts":    {ID: "a"},
		"no state dir": {ID: "a", Dir: t.TempDir(), Mounts: good},
		"bad name":     {ID: "a", Mounts: []memory.Mount{{Scope: role, Name: "A B"}}},
		"twice":        {ID: "a", Mounts: []memory.Mount{{Scope: role}, {Scope: role, Name: "x"}}},
	}
	for name, sp := range tests {
		if _, err := st.OpenSession(ctx, sp); !errors.Is(err, memory.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := st.OpenSession(ctx, memory.SessionSpec{ID: "a", Mounts: []memory.Mount{{Scope: memory.Scope{"Bad"}}}}); !errors.Is(err, memory.ErrInvalidScope) {
		t.Errorf("bad scope: %v", err)
	}
	sp := spec(t, "busy")
	writeFile(t, filepath.Join(sp.Dir, "x.md"), "x")
	if _, err := st.OpenSession(ctx, sp); !errors.Is(err, memory.ErrInvalidOption) {
		t.Errorf("non-empty folder: %v", err)
	}
}

func TestSessionAPI(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	if _, err := st.Commit(ctx, role, "", []memory.Change{put("a.md", "a\n"), put("b.md", "b\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	s, err := st.OpenSession(ctx, memory.SessionSpec{ID: "api", Mounts: []memory.Mount{{Scope: role, Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if s.Path(role) != "" || s.Base(role) == "" || s.Base(project) != "" {
		t.Fatal("API session paths")
	}
	if err := s.Delete(role, "a.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(role, "a.md"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Read deleted: %v", err)
	}
	if _, err := s.Read(role, "../x.md"); !errors.Is(err, memory.ErrForbiddenPath) {
		t.Fatalf("Read traversal: %v", err)
	}
	if _, err := s.Read(project, "a.md"); !errors.Is(err, memory.ErrInvalidScope) {
		t.Fatalf("Read unmounted: %v", err)
	}
	if err := s.Write(role, &memory.Note{Path: "c.md", Body: "c\n"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Read(role, "c.md"); err != nil || n.Body != "c\n" {
		t.Fatalf("Read overlay = %+v, %v", n, err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := files2(t, st, role); !mapsEqual(got, map[string]string{"b.md": "b\n", "c.md": "c\n"}) {
		t.Fatalf("after API session: %q", got)
	}
}
