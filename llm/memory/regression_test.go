package memory_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/llm/memory/internal/diff3"
)

// TestSessionAPIRefreshKeepsChanges: an API-only session's uncommitted
// Write and Delete survive Refresh and are merged on the next commit
// against the content they were made from.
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
	// Meanwhile main edits the other end of a.md and makes the same change
	// to same.md.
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
	res, err := s.Commit(ctx, "after refresh")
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

func distinctLines(tag string, n int) string {
	var sb strings.Builder
	for i := range n {
		fmt.Fprintf(&sb, "%s line %d\n", tag, i)
	}
	return sb.String()
}

// TestCommitMergeWorstCase: three versions of a note that share no line
// are the diff's quadratic worst case. The work budget makes the commit
// write a sibling quickly instead of spending minutes of CPU.
func TestCommitMergeWorstCase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	base := commit(t, st, "", put("n.txt", distinctLines("o", 30000)))
	commit(t, st, base.Revision, put("n.txt", distinctLines("a", 30000)))
	res, err := st.Commit(ctx, demo, base.Revision, []memory.Change{put("n.txt", distinctLines("b", 30000))}, memory.Meta{Session: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Siblings) != 1 {
		t.Fatalf("result = %+v, want one sibling", res)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.Commit(canceled, demo, base.Revision, []memory.Change{put("n.txt", distinctLines("c", 100))}, memory.Meta{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("commit with a canceled context: %v", err)
	}
}

// TestCommitMergeBudgetPerCommit: the diff work budget is shared by all
// of a commit's merges. Three files whose clean merges cost u steps each
// get a budget of 2.5u: two merge, the third becomes a sibling. The step
// count is deterministic, so this does not depend on timing.
func TestCommitMergeBudgetPerCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	o := distinctLines("o", 400)
	lines := strings.SplitAfter(o, "\n")
	for i := 0; i < 200; i += 2 {
		lines[i] = "main " + lines[i]
	}
	head := strings.Join(lines, "")
	mine := o + "appended\n"
	one := diff3.NewBudget(0)
	if _, ok, err := diff3.Merge(ctx, o, head, mine, one); err != nil || !ok {
		t.Fatalf("calibration merge: %v, %v", ok, err)
	}
	u := one.Used()
	paths := []string{"a.txt", "b.txt", "c.txt"}
	run := func(steps int) *memory.Result {
		st := newStore(t, memory.WithLimits(memory.Limits{MergeSteps: steps}))
		var base, main []memory.Change
		for _, p := range paths {
			base = append(base, put(p, o))
			main = append(main, put(p, head))
		}
		b, err := st.Commit(ctx, demo, "", base, memory.Meta{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(ctx, demo, b.Revision, main, memory.Meta{}); err != nil {
			t.Fatal(err)
		}
		var mineCh []memory.Change
		for _, p := range paths {
			mineCh = append(mineCh, put(p, mine))
		}
		res, err := st.Commit(ctx, demo, b.Revision, mineCh, memory.Meta{Session: "s"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run(3 * u); len(res.Siblings) != 0 {
		t.Fatalf("budget 3u: siblings %v, want none", res.Siblings)
	}
	if res := run(2*u + u/2); len(res.Siblings) != 1 || res.Siblings[0] != "c~s.txt" {
		t.Fatalf("budget 2.5u: siblings %v, want [c~s.txt]", res.Siblings)
	}
	if res := run(-1); len(res.Siblings) != 0 {
		t.Fatalf("unlimited budget: siblings %v, want none", res.Siblings)
	}
}

// countingBlobs counts the Gets of one object, to see that a retried
// commit does not merge the same content again.
type countingBlobs struct {
	*memory.Memory
	target [32]byte
	gets   int
}

func (c *countingBlobs) Get(ctx context.Context, sc memory.Scope, s [32]byte) ([]byte, error) {
	if s == c.target {
		c.gets++
	}
	return c.Memory.Get(ctx, sc, s)
}

type countingHeads struct {
	*memory.Memory
	moves int
	st    *memory.Store
	tb    testing.TB
}

// Swap lets another commit win the first few races, each touching an
// unrelated file, so the commit under test must merge again.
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

func TestCommitRetryKeepsMerge(t *testing.T) {
	t.Parallel()
	m := memory.NewMemory()
	plain, err := memory.New(m, m)
	if err != nil {
		t.Fatal(err)
	}
	base := commit(t, plain, "", put("n.md", "1\n2\n3\n"))
	commit(t, plain, base.Revision, put("n.md", "one\n2\n3\n"))
	h := &countingHeads{Memory: m, moves: 3, st: plain, tb: t}
	cb := &countingBlobs{Memory: m, target: sha([]byte("one\n2\n3\n"))}
	st, err := memory.New(cb, h)
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.Commit(t.Context(), demo, base.Revision, []memory.Change{put("n.md", "1\n2\nthree\n")}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	if got := files(t, plain)["n.md"]; got != "one\n2\nthree\n" || !res.Merged {
		t.Fatalf("merged n.md = %q (%+v)", got, res)
	}
	if cb.gets != 1 {
		t.Fatalf("the head's content was read %d times over the retries, want once", cb.gets)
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
// deleted as the change's base); a bare Store.Commit without a base keeps
// the file and says so instead of dropping the delete silently.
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
	res, err := fresh.Commit(ctx, demo, r0.Revision, []memory.Change{del("b.md")}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	if files(t, st)["b.md"] != "b\n" {
		t.Fatal("b.md deleted without a base to check it against")
	}
	var kept bool
	for _, e := range res.Events {
		kept = kept || (e.Path == "b.md" && e.Kind == memory.MergeKeptEdit)
	}
	if !kept || !strings.Contains(strings.Join(res.Notes, "\n"), "b.md: deleted here, but the base revision was removed") {
		t.Fatalf("result = %+v, want a kept-file event and note for b.md", res)
	}
}
