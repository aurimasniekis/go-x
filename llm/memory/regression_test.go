package memory_test

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// TestSessionAPIRefreshKeepsChanges: an API-only session's uncommitted
// Write and Delete survive Refresh. The next commit is rejected for the file
// that also changed in the collection; after ReadHead, a redone change and
// Resolve it goes through.
func TestSessionAPIRefreshKeepsChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	r := commit(t, st, "", put("a.md", "1\n2\n3\n4\n5\n"), put("gone.md", "g\n"), put("same.md", "s\n"))
	s, err := st.OpenSession(ctx, memory.SessionSpec{ID: "api-refresh", Mounts: []memory.Mount{{Scope: demo, Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(demo, &memory.Note{Path: "x.md", Body: "new\n"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(demo, &memory.Note{Path: "a.md", Body: "one\n2\n3\n4\n5\n"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(demo, "gone.md"); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(demo, &memory.Note{Path: "same.md", Body: "S\n"}); err != nil {
		t.Fatal(err)
	}
	// Meanwhile main edits a.md and makes the same change to same.md.
	commit(t, st, r.Revision, put("a.md", "1\n2\n3\n4\nfive\n"), put("same.md", "S\n"))
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Read(demo, "x.md"); err != nil || n.Body != "new\n" {
		t.Fatalf("Read x.md after Refresh = %+v, %v", n, err)
	}
	if n, err := s.Read(demo, "a.md"); err != nil || n.Body != "one\n2\n3\n4\n5\n" {
		t.Fatalf("Read a.md after Refresh = %+v, %v", n, err)
	}
	if _, err := s.Read(demo, "gone.md"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Read gone.md after Refresh: %v", err)
	}
	_, err = s.Commit(ctx, "after refresh")
	ce, ok := errors.AsType[*memory.ConflictError](err)
	if !errors.Is(err, memory.ErrConflict) || !ok || len(ce.Conflicts) != 1 || ce.Conflicts[0].Path != "a.md" || ce.Conflicts[0].Version != hexSum("1\n2\n3\n4\nfive\n") {
		t.Fatalf("Commit = %v, want a conflict on a.md", err)
	}
	if got := files(t, st); got["a.md"] != "1\n2\n3\n4\nfive\n" || got["x.md"] != "" || got["gone.md"] != "g\n" {
		t.Fatalf("a rejected commit wrote %q", got)
	}
	theirs, err := s.ReadHead(ctx, demo, "a.md")
	if err != nil || theirs.Body != "1\n2\n3\n4\nfive\n" {
		t.Fatalf("ReadHead = %+v, %v", theirs, err)
	}
	if err := s.Write(demo, &memory.Note{Path: "a.md", Body: "one\n2\n3\n4\nfive\n"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve(ctx, demo, "a.md"); err != nil {
		t.Fatal(err)
	}
	res, err := s.Commit(ctx, "after resolve")
	if err != nil || len(res) != 1 {
		t.Fatalf("Commit = %+v, %v", res, err)
	}
	want := map[string]string{"a.md": "one\n2\n3\n4\nfive\n", "same.md": "S\n", "x.md": "new\n"}
	if got := files(t, st); !mapsEqual(got, want) {
		t.Fatalf("after commit: %q, want %q", got, want)
	}
}

// TestCommitLimitsAllowShrinking: a collection over a lowered limit can
// still delete and shrink files, but not grow.
func TestCommitLimitsAllowShrinking(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := memory.NewMemory()
	big, err := memory.New(m, m)
	if err != nil {
		t.Fatal(err)
	}
	r := commit(t, big, "", put("a.md", "aaaa"), put("b.md", "bbbb"), put("c.md", "cccc"))
	small, err := memory.New(m, m, memory.WithLimits(memory.Limits{Files: 1, CollectionBytes: 4}))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := small.Commit(ctx, demo, r.Revision, []memory.Change{del("a.md")}, memory.Meta{})
	if err != nil {
		t.Fatalf("delete over the file limit: %v", err)
	}
	r3, err := small.Commit(ctx, demo, r2.Revision, []memory.Change{put("b.md", "b")}, memory.Meta{})
	if err != nil {
		t.Fatalf("shrink over the size limit: %v", err)
	}
	if _, err := small.Commit(ctx, demo, r3.Revision, []memory.Change{put("d.md", "d")}, memory.Meta{}); !errors.Is(err, memory.ErrTooLarge) {
		t.Fatalf("grow over the file limit: %v", err)
	}
	if _, err := small.Commit(ctx, demo, r3.Revision, []memory.Change{put("b.md", "bbbbbb")}, memory.Meta{}); !errors.Is(err, memory.ErrTooLarge) {
		t.Fatalf("grow over the size limit: %v", err)
	}
}

// TestSecretScanPathsAndMeta: secrets in paths and commit metadata are
// refused (paths even when masking) or masked, and never echoed.
func TestSecretScanPathsAndMeta(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tok := fakeToken()
	for _, p := range []memory.SecretPolicy{memory.SecretReject, memory.SecretMask} {
		st := newStore(t, memory.WithSecretPolicy(p))
		_, err := st.Commit(ctx, demo, "", []memory.Change{put(tok+".md", "x\n")}, memory.Meta{})
		if !errors.Is(err, memory.ErrSecret) || strings.Contains(err.Error(), tok) {
			t.Fatalf("policy %d: secret path: %v", p, err)
		}
	}
	reject := newStore(t)
	for _, m := range []memory.Meta{{Reason: "used " + tok}, {Author: tok}, {Session: tok}, {Key: tok}} {
		_, err := reject.Commit(ctx, demo, "", []memory.Change{put("a.md", "x\n")}, m)
		if !errors.Is(err, memory.ErrSecret) || strings.Contains(err.Error(), tok) {
			t.Fatalf("secret in %+v: %v", m, err)
		}
	}
	mask := newStore(t, memory.WithSecretPolicy(memory.SecretMask))
	res := commit(t, mask, "", put("a.md", "x\n"))
	res, err := mask.Commit(ctx, demo, res.Revision, []memory.Change{put("a.md", "y\n")}, memory.Meta{Reason: "used " + tok})
	if err != nil {
		t.Fatal(err)
	}
	rev, err := mask.Collection(demo).Revision(ctx, res.Revision)
	if err != nil || strings.Contains(rev.Reason, tok) || !strings.HasPrefix(rev.Reason, "used ") {
		t.Fatalf("masked reason = %q, %v", rev.Reason, err)
	}
	allow := newStore(t, memory.WithSecretPolicy(memory.SecretAllow))
	commit(t, allow, "", put(tok+".md", "x\n"))
}

type countingHeads struct {
	*memory.Memory
	moves int
	st    *memory.Store
	tb    testing.TB
}

// Swap lets another commit win the first few races, each touching an
// unrelated file, so the commit under test must check again.
func (h *countingHeads) Swap(ctx context.Context, sc memory.Scope, old, next string) error {
	if h.moves > 0 {
		h.moves--
		head, err := h.Head(ctx, sc)
		if err != nil {
			return err
		}
		if _, err := h.st.Commit(ctx, sc, head, []memory.Change{put("other"+strconv.Itoa(h.moves)+".md", "o\n")}, memory.Meta{}); err != nil {
			h.tb.Errorf("racing commit: %v", err)
		}
	}
	return h.Memory.Swap(ctx, sc, old, next)
}

// TestCommitRetryAfterRacingCommits: commits that win the head's
// compare-and-swap race over unrelated files do not conflict; the commit is
// checked again and lands on top of them.
func TestCommitRetryAfterRacingCommits(t *testing.T) {
	t.Parallel()
	m := memory.NewMemory()
	plain, err := memory.New(m, m)
	if err != nil {
		t.Fatal(err)
	}
	base := commit(t, plain, "", put("n.md", "1\n2\n3\n"))
	h := &countingHeads{Memory: m, moves: 3, st: plain, tb: t}
	st, err := memory.New(m, h)
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.Commit(t.Context(), demo, base.Revision, []memory.Change{put("n.md", "1\n2\nthree\n")}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	got := files(t, plain)
	if got["n.md"] != "1\n2\nthree\n" || len(got) != 4 || !res.Merged {
		t.Fatalf("files = %q (%+v)", got, res)
	}
}

func TestRevisionIsACopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	base := commit(t, st, "", put("a.md", "a\n"))
	commit(t, st, "", put("b.md", "b\n")) // merged onto base: has a MergeRecord
	_ = base
	c := st.Collection(demo)
	rev, err := c.Revision(ctx, "")
	if err != nil || rev.Merge == nil || len(rev.Changes) == 0 {
		t.Fatalf("Revision = %+v, %v", rev, err)
	}
	rev.Changes[0].Path = "changed"
	rev.Merge.Onto = "changed"
	log, err := c.Log(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	log[0].Changes[0].Path = "changed too"
	again, err := c.Revision(ctx, "")
	if err != nil || again.Changes[0].Path == "changed" || again.Changes[0].Path == "changed too" || again.Merge.Onto == "changed" {
		t.Fatalf("the store's copy was modified: %+v", again)
	}
}

func TestMySQLScopeWidth(t *testing.T) {
	t.Parallel()
	longest := make(memory.Scope, memory.MaxScopeSegments)
	for i := range longest {
		longest[i] = strings.Repeat(string(rune('a'+i)), 64)
	}
	if err := longest.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := len(longest.String() + "/.gc"); got != memory.MaxScopeBytes {
		t.Fatalf("MaxScopeBytes = %d, longest backend scope %d", memory.MaxScopeBytes, got)
	}
	m := regexp.MustCompile(`VARCHAR\((\d+)\)`).FindStringSubmatch(memory.DialectMySQL().TextType)
	if m == nil {
		t.Fatalf("MySQL text type %q", memory.DialectMySQL().TextType)
	}
	if n, _ := strconv.Atoi(m[1]); n < memory.MaxScopeBytes {
		t.Fatalf("MySQL scope column holds %d bytes, scopes need %d", n, memory.MaxScopeBytes)
	}
}

// badRepo returns a fixed tree, as a hostile or broken remote could.
type badRepo struct{ t *memory.Tree }

func (b badRepo) Checkout(context.Context, memory.Scope, string, []string) (*memory.Tree, error) {
	return b.t, nil
}

func (badRepo) Commit(context.Context, memory.Scope, string, []memory.Change, memory.Meta) (*memory.Result, error) {
	return &memory.Result{}, nil
}

func TestSessionRefusesBadTrees(t *testing.T) {
	t.Parallel()
	good := []byte("x\n")
	for name, f := range map[string]memory.TreeFile{
		"traversal":   {Path: "../other/x.md", Blob: hexSum("x\n"), Data: good},
		"absolute":    {Path: "/x.md", Blob: hexSum("x\n"), Data: good},
		"harness":     {Path: ".claude/settings.json", Blob: hexSum("x\n"), Data: good},
		"hidden":      {Path: "a/.x.md", Blob: hexSum("x\n"), Data: good},
		"wrong hash":  {Path: "x.md", Blob: hexSum("y\n"), Data: good},
		"not cleaned": {Path: "a/../x.md", Blob: hexSum("x\n"), Data: good},
	} {
		repo := badRepo{&memory.Tree{Files: []memory.TreeFile{f}}}
		sp := spec(t, "bad")
		_, err := memory.OpenSession(t.Context(), repo, sp)
		if !errors.Is(err, memory.ErrCorrupt) {
			t.Errorf("%s: OpenSession = %v, want ErrCorrupt", name, err)
		}
	}
	ok := badRepo{&memory.Tree{Files: []memory.TreeFile{{Path: ".memory/policy.json", Blob: hexSum("{}"), Data: []byte("{}")}}}}
	if _, err := memory.OpenSession(t.Context(), ok, memory.SessionSpec{ID: "ok", Mounts: []memory.Mount{{Scope: demo}}}); err != nil {
		t.Fatalf("policy files: %v", err)
	}
}

// switchRepo lets a test move a session to another Store over the same
// backend (one without cached revisions).
type switchRepo struct{ memory.Repository }

// TestBaseGoneDeletes: maintenance removed the base revision a delete was
// made from. A session still applies its delete (it sends the content it
// deleted as the change's base); a bare Store.Commit without a base cannot
// tell whether the file changed, so it conflicts instead of dropping the
// delete silently.
func TestBaseGoneDeletes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := memory.NewMemory()
	st, err := memory.New(m, m)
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
	fresh, err := memory.New(m, m) // no cached revisions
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
