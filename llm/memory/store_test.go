package memory_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/redact"
)

// fakeToken builds a token-shaped string at run time, so that secret
// scanners do not flag the source.
func fakeToken() string { return "gh" + "p_" + strings.Repeat("a1B2", 9) }

func TestCommitValidation(t *testing.T) {
	t.Parallel()
	st := newStore(t, memory.WithForbidden("private/", "*.secret.md"), memory.WithLimits(memory.Limits{NoteBytes: 100, Depth: 2}))
	tests := []struct {
		name string
		ch   memory.Change
		meta memory.Meta
		want error
	}{
		{"absolute", put("/a.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"dot dot", put("../a.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"unclean", put("a//b.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"backslash", put("a\\b.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"control", put("a\tb.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"combining", put("e"+string(rune(0x301))+".md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"zero width", put("a"+string(rune(0x200b))+".md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"too deep", put("a/b/c/d.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"git", put(".git/config.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"claude", put("x/.claude/settings.json", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"mcp", put(".mcp.json", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"hidden", put(".hidden.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"policy without right", put(".memory/policy.json", "{}"), memory.Meta{}, memory.ErrForbiddenPath},
		{"extension", put("a.sh", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"no extension", put("README", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"forbidden dir", put("private/a.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"forbidden glob", put("x.secret.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"sibling form", put("a~b.md", "x"), memory.Meta{}, memory.ErrForbiddenPath},
		{"not UTF-8", put("a.md", "\xff"), memory.Meta{}, memory.ErrInvalidContent},
		{"NUL", put("a.md", "a\x00"), memory.Meta{}, memory.ErrInvalidContent},
		{"too large", put("a.md", strings.Repeat("x", 101)), memory.Meta{}, memory.ErrTooLarge},
		{"secret", put("a.md", "first\ntoken "+fakeToken()+"\n"), memory.Meta{}, memory.ErrSecret},
		{"bad op", memory.Change{Op: "move", Path: "a.md"}, memory.Meta{}, memory.ErrInvalidOption},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := st.Commit(t.Context(), demo, "", []memory.Change{tt.ch}, tt.meta)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if strings.Contains(err.Error(), fakeToken()) {
				t.Fatal("error message contains the secret")
			}
		})
	}
	if _, err := st.Commit(t.Context(), demo, "", []memory.Change{put(".memory/policy.json", "{}")}, memory.Meta{Policy: true}); err != nil {
		t.Fatalf("policy file with the right: %v", err)
	}
	if _, err := st.Commit(t.Context(), demo, "", []memory.Change{put("a.md", "1"), put("a.md", "2")}, memory.Meta{}); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("duplicate path: %v", err)
	}
	if _, err := st.Commit(t.Context(), memory.Scope{"Bad"}, "", nil, memory.Meta{}); !errors.Is(err, memory.ErrInvalidScope) {
		t.Fatalf("bad scope: %v", err)
	}
	if _, err := st.Commit(t.Context(), demo, "nope", nil, memory.Meta{}); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("bad base: %v", err)
	}
}

func TestSecretPolicies(t *testing.T) {
	t.Parallel()
	text := "token " + fakeToken() + "\n"
	masked := newStore(t, memory.WithSecretPolicy(memory.SecretMask))
	commit(t, masked, "", put("a.md", text))
	if got := files(t, masked)["a.md"]; strings.Contains(got, fakeToken()) || got == text {
		t.Fatalf("masked content = %q", got)
	}
	allowed := newStore(t, memory.WithSecretPolicy(memory.SecretAllow))
	commit(t, allowed, "", put("a.md", text))
	if got := files(t, allowed)["a.md"]; got != text {
		t.Fatalf("allowed content = %q", got)
	}
	r := redact.New()
	r.Add("hunter2-correct-horse")
	custom := newStore(t, memory.WithRedactor(r))
	if _, err := custom.Commit(t.Context(), demo, "", []memory.Change{put("a.md", "pw hunter2-correct-horse\n")}, memory.Meta{}); !errors.Is(err, memory.ErrSecret) {
		t.Fatalf("registered secret: %v", err)
	}
}

func TestCommitLimits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t, memory.WithLimits(memory.Limits{Files: 2, CollectionBytes: 10, CommitBytes: 8}))
	if _, err := st.Commit(ctx, demo, "", []memory.Change{put("a.md", "12345"), put("b.md", "12345")}, memory.Meta{}); !errors.Is(err, memory.ErrTooLarge) {
		t.Fatalf("commit bytes: %v", err)
	}
	r := commit(t, st, "", put("a.md", "1234"), put("b.md", "1234"))
	if _, err := st.Commit(ctx, demo, r.Revision, []memory.Change{put("c.md", "1")}, memory.Meta{}); !errors.Is(err, memory.ErrTooLarge) {
		t.Fatalf("file count: %v", err)
	}
	if _, err := st.Commit(ctx, demo, r.Revision, []memory.Change{put("a.md", "1234567")}, memory.Meta{}); !errors.Is(err, memory.ErrTooLarge) {
		t.Fatalf("collection bytes: %v", err)
	}
	unlimited := newStore(t, memory.WithLimits(memory.Limits{NoteBytes: -1, Depth: -1}), memory.WithExtensions())
	commit(t, unlimited, "", put("a/b/c/d/e/f/g", strings.Repeat("x", 2<<20)))
}

func TestNewOptions(t *testing.T) {
	t.Parallel()
	m := memory.NewMemory()
	for name, opt := range map[string]memory.Option{
		"retries": memory.WithRetries(-1),
		"clock":   memory.WithClock(nil),
		"secrets": memory.WithSecretPolicy(9),
		"pattern": memory.WithForbidden("["),
	} {
		if _, err := memory.New(m, m, opt); !errors.Is(err, memory.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := memory.New(nil, m); !errors.Is(err, memory.ErrInvalidOption) {
		t.Error("nil blobs accepted")
	}
}

// movingHeads is a Heads whose swaps always lose.
type movingHeads struct{ *memory.Memory }

func (movingHeads) Swap(context.Context, memory.Scope, string, string) error {
	return memory.ErrHeadMoved
}

func TestCommitBusy(t *testing.T) {
	t.Parallel()
	m := memory.NewMemory()
	st, err := memory.New(m, movingHeads{m}, memory.WithRetries(2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commit(t.Context(), demo, "", []memory.Change{put("a.md", "x")}, memory.Meta{}); !errors.Is(err, memory.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
}

func TestCommitNoopAndObserver(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	st := newStore(t, memory.WithObserver(func(memory.Scope, *memory.Result) { calls.Add(1) }))
	r1 := commit(t, st, "", put("a.md", "x\n"))
	r2 := commit(t, st, r1.Revision, put("a.md", "x\n"))
	r3 := commit(t, st, r1.Revision)
	if r2.Revision != r1.Revision || r3.Revision != r1.Revision || calls.Load() != 1 {
		t.Fatalf("no-op commits made revisions: %s %s %s, %d observer calls", r1.Revision, r2.Revision, r3.Revision, calls.Load())
	}
	r4 := commit(t, st, r1.Revision, put("MEMORY.md", "hand-written"))
	if r4.Revision != r1.Revision || len(r4.Notes) != 1 || r4.Events[0].Kind != memory.MergeIgnored {
		t.Fatalf("index edit = %+v", r4)
	}
}

func TestStoredIndex(t *testing.T) {
	t.Parallel()
	st := newStore(t, memory.WithStoredIndex(memory.RenderOptions{Title: "Demo"}))
	commit(t, st, "", put("a.md", "---\ndescription: first\n---\nA\n"), put("b.md", "# Second\n"), put("c.txt", "text"))
	got := files(t, st)[memory.IndexFile]
	want := "# Demo\n\n> " + memory.DefaultPreamble + "\n\n## Notes\n\n- [a](a.md) — first\n- [b](b.md) — Second\n"
	if got != want {
		t.Fatalf("stored index =\n%s\nwant\n%s", got, want)
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	st := newStore(t, memory.WithClock(func() time.Time { return now }))
	c := st.Collection(demo)
	r1 := commit(t, st, "", put("a.md", "v1\n"), put("b.md", "b\n"))
	r2 := commit(t, st, r1.Revision, put("a.md", "v2\n"))
	r3 := commit(t, st, r2.Revision, del("b.md"), put("c.md", "c\n"))

	log, err := c.Log(ctx, "a.md", 0)
	if err != nil || len(log) != 2 || log[0].Hash != r2.Revision || log[1].Hash != r1.Revision || !log[0].At.Equal(now) {
		t.Fatalf("Log(a.md) = %+v, %v", log, err)
	}
	if all, _ := c.Log(ctx, "", 2); len(all) != 2 || all[0].Hash != r3.Revision {
		t.Fatalf("Log(\"\", 2) = %+v", all)
	}
	diff, err := c.Diff(ctx, r1.Revision, r3.Revision)
	if err != nil || len(diff) != 3 || diff[0].Op != "modify" || diff[1].Op != "delete" || diff[2].Op != "add" {
		t.Fatalf("Diff = %+v, %v", diff, err)
	}
	if n, err := c.Read(ctx, r1.Revision, "a.md"); err != nil || n.Body != "v1\n" {
		t.Fatalf("Read old = %+v, %v", n, err)
	}
	if _, err := c.Read(ctx, "", "b.md"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Read deleted: %v", err)
	}
	if _, err := c.Revert(ctx, r1.Revision, "b.md", memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Revert(ctx, r1.Revision, "c.md", memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	got := files(t, st)
	if got["b.md"] != "b\n" || got["c.md"] != "" {
		t.Fatalf("after reverts: %q", got)
	}
	if _, err := c.Revert(ctx, "", "b.md", memory.Meta{}); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("Revert without revision: %v", err)
	}
	head, _ := c.Head(ctx)
	rev, err := c.Revision(ctx, head)
	if err != nil || !strings.HasPrefix(rev.Reason, "revert c.md") {
		t.Fatalf("revert revision = %+v, %v", rev, err)
	}
	if _, err := st.Collection(memory.MustParseScope("empty")).Revision(ctx, ""); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Revision of an empty collection: %v", err)
	}
	if _, err := st.Collection(memory.Scope{}).Head(ctx); !errors.Is(err, memory.ErrInvalidScope) {
		t.Fatalf("invalid scope: %v", err)
	}
}

func TestConflictsAndIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	base := commit(t, st, "", put("n.md", "---\nname: n\ndescription: d\n---\nx\n"), put("t.txt", "x\n"), put("m.md", "links [[n]] [[missing]]\n"))
	commit(t, st, base.Revision, put("n.md", "---\nname: n\ndescription: d\n---\nmain\n"), put("t.txt", "main\n"))
	r := commit(t, st, base.Revision, put("n.md", "---\nname: n\ndescription: d\n---\nses\n"), put("t.txt", "ses\n"))
	if len(r.Siblings) != 2 {
		t.Fatalf("siblings = %v", r.Siblings)
	}
	conf, err := st.Collection(demo).Conflicts(ctx)
	if err != nil || len(conf) != 2 || conf[0].Conflict != "n.md" || conf[1].Conflict != "t.txt" {
		t.Fatalf("Conflicts = %+v, %v", conf, err)
	}
	ix, err := st.Collection(demo).Index(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, p := range ix.Problems {
		kinds = append(kinds, p.Kind+":"+p.Path)
	}
	if strings.Join(kinds, ",") != "dangling-link:m.md" {
		t.Fatalf("problems = %v", kinds)
	}
}

func TestIdempotentKeyAcrossMerges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	base := commit(t, st, "", put("a.md", "a\n"), put("b.md", "1\n2\n3\n"))
	commit(t, st, base.Revision, put("b.md", "1\n2\nTHREE\n"))
	ch := []memory.Change{put("b.md", "ONE\n2\n3\n")}
	r1, err := st.Commit(ctx, demo, base.Revision, ch, memory.Meta{Key: "k"})
	if err != nil || !r1.Merged {
		t.Fatalf("first = %+v, %v", r1, err)
	}
	commit(t, st, r1.Revision, put("c.md", "c\n"))
	r2, err := st.Commit(ctx, demo, base.Revision, ch, memory.Meta{Key: "k"})
	if err != nil || !r2.Replayed || r2.Revision != r1.Revision || !r2.Merged {
		t.Fatalf("retry = %+v, %v", r2, err)
	}
}
