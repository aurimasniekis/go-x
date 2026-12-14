package memory_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// TestStrictResumeAfterConflict: a folder session whose pending change
// conflicts can always be reopened. OpenSession returns the session together
// with the *ConflictError, so the agent can ReadHead, redo, Resolve and
// commit; Close then removes the folder.
func TestStrictResumeAfterConflict(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := strictDirStore(t)
	r0 := commit2(t, st, role, "", put("n.md", "1\n"))
	sp := spec(t, "stuck")
	s, err := st.OpenSession(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	commit2(t, st, role, r0, put("n.md", "1\n2\n"))
	writeFile(t, s.Path(role)+"/n.md", "mine\n")
	if err := s.Close(ctx); !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("Close: %v", err)
	}
	for i := range 3 {
		s, err = st.OpenSession(ctx, sp)
		if !errors.Is(err, memory.ErrConflict) || s == nil {
			t.Fatalf("reopen %d: session=%v err=%v", i, s != nil, err)
		}
		if _, ok := errors.AsType[*memory.ConflictError](err); !ok {
			t.Fatalf("reopen %d: not a *ConflictError: %v", i, err)
		}
	}
	cur, err := s.ReadHead(ctx, role, "n.md")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, s.Path(role)+"/n.md", cur.Body+"mine\n")
	if err := s.Resolve(ctx, role, "n.md"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatalf("Close after resolve: %v", err)
	}
	if got := files2(t, st, role)["n.md"]; got != "1\n2\nmine\n" {
		t.Fatalf("head: %q", got)
	}
}

// TestStrictMergedFalse: a strict commit onto a moved head never reports a
// merge.
func TestStrictMergedFalse(t *testing.T) {
	t.Parallel()
	st := strictStore(t)
	r0 := commit(t, st, "", put("a.md", "a\n"), put("b.md", "b\n"))
	commit(t, st, r0.Revision, put("a.md", "a2\n"))
	res := commit(t, st, r0.Revision, put("b.md", "b2\n"))
	if res.Merged {
		t.Fatalf("Merged = true in strict mode: %+v", res)
	}
}
