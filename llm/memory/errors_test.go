package memory_test

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/objstore"
)

type fullBackend interface {
	memory.Blobs
	memory.BlobLister
	memory.Heads
}

type objDir struct {
	*memory.ObjstoreBlobs
	*memory.Dir
}

func (o objDir) Put(ctx context.Context, s memory.Scope, h [32]byte, d []byte) error {
	return o.ObjstoreBlobs.Put(ctx, s, h, d)
}

func (o objDir) Get(ctx context.Context, s memory.Scope, h [32]byte) ([]byte, error) {
	return o.ObjstoreBlobs.Get(ctx, s, h)
}

func (o objDir) Delete(ctx context.Context, s memory.Scope, h [32]byte, before time.Time) (bool, error) {
	return o.ObjstoreBlobs.Delete(ctx, s, h, before)
}

func (o objDir) Touch(ctx context.Context, s memory.Scope, h [32]byte, at time.Time) error {
	return o.ObjstoreBlobs.Touch(ctx, s, h, at)
}

func (o objDir) List(ctx context.Context, s memory.Scope) iter.Seq2[[32]byte, error] {
	return o.ObjstoreBlobs.List(ctx, s)
}

func allBackends(t *testing.T) map[string]fullBackend {
	t.Helper()
	local, err := objstore.NewLocal(t.TempDir() + "/objects")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]fullBackend{
		"memory":   memory.NewMemory(),
		"dir":      newDir(t),
		"sql":      newSQL(t),
		"objstore": objDir{newObjstoreBlobs(t, local), newDir(t)},
	}
}

// TestBackendErrors checks that every backend refuses bad scopes and
// canceled contexts on every method.
func TestBackendErrors(t *testing.T) {
	t.Parallel()
	for name, b := range allBackends(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			live := t.Context()
			canceled, cancel := context.WithCancel(live)
			cancel()
			sum := sha([]byte("x"))
			for _, bad := range []memory.Scope{{}, {".."}, {"a/b"}, {""}} {
				if err := b.Put(live, bad, sum, []byte("x")); err == nil {
					t.Errorf("Put(%q) succeeded", bad)
				}
				if _, err := b.Get(live, bad, sum); err == nil {
					t.Errorf("Get(%q) succeeded", bad)
				}
				if _, err := b.Delete(live, bad, sum, time.Now()); err == nil {
					t.Errorf("Delete(%q) succeeded", bad)
				}
				if err := b.Touch(live, bad, sum, time.Now()); err == nil {
					t.Errorf("Touch(%q) succeeded", bad)
				}
				for _, err := range b.List(live, bad) {
					if err == nil {
						t.Errorf("List(%q) yielded no error", bad)
					}
					break
				}
				if _, err := b.Head(live, bad); err == nil {
					t.Errorf("Head(%q) succeeded", bad)
				}
				if err := b.Swap(live, bad, "", strings.Repeat("a", 64)); err == nil {
					t.Errorf("Swap(%q) succeeded", bad)
				}
			}
			if err := b.Put(live, demo, sum, []byte("x")); err != nil {
				t.Fatal(err)
			}
			if err := b.Put(canceled, demo, sum, []byte("x")); err == nil {
				t.Error("Put on a canceled context succeeded")
			}
			if _, err := b.Get(canceled, demo, sum); err == nil {
				t.Error("Get on a canceled context succeeded")
			}
			if _, err := b.Delete(canceled, demo, sum, time.Now()); err == nil {
				t.Error("Delete on a canceled context succeeded")
			}
			if err := b.Touch(canceled, demo, sum, time.Now()); err == nil {
				t.Error("Touch on a canceled context succeeded")
			}
			for _, err := range b.List(canceled, demo) {
				if err == nil {
					t.Error("List on a canceled context yielded a sum")
				}
				break
			}
			if _, err := b.Head(canceled, demo); err == nil && name != "dir" && name != "objstore" {
				t.Error("Head on a canceled context succeeded")
			}
			if err := b.Swap(canceled, demo, "", strings.Repeat("a", 64)); err == nil {
				t.Error("Swap on a canceled context succeeded")
			}
			// Deleting a missing sum is not an error; a stopped List stops.
			if ok, err := b.Delete(live, demo, sha([]byte("missing")), time.Now()); err != nil || ok {
				t.Errorf("Delete missing = %v, %v", ok, err)
			}
			if err := b.Put(live, demo, sha([]byte("y")), []byte("y")); err != nil {
				t.Fatal(err)
			}
			for _, err := range b.List(live, demo) {
				if err != nil {
					t.Fatal(err)
				}
				break
			}
			if err := b.Swap(live, demo, "", ""); err == nil {
				t.Error("Swap to an empty revision succeeded")
			}
		})
	}
}

func TestCollectionErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := newStore(t)
	c := st.Collection(demo)
	unknown := strings.Repeat("a", 64)
	if _, err := c.Revision(ctx, ""); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Revision on an empty collection: %v", err)
	}
	if ix, err := c.Index(ctx, ""); err != nil || len(ix.Notes) != 0 {
		t.Fatalf("Index on an empty collection: %v, %v", ix, err)
	}
	if revs, err := c.Log(ctx, "", 0); err != nil || len(revs) != 0 {
		t.Fatalf("Log on an empty collection: %v, %v", revs, err)
	}
	r, err := st.Commit(ctx, demo, "", []memory.Change{put("a.md", "a\n")}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{unknown, "not-a-hash"} {
		if _, err := c.Revision(ctx, rev); err == nil {
			t.Errorf("Revision(%q) succeeded", rev)
		}
		if _, err := c.Snapshot(ctx, rev); err == nil {
			t.Errorf("Snapshot(%q) succeeded", rev)
		}
		if _, err := c.ReadFile(ctx, rev, "a.md"); err == nil {
			t.Errorf("ReadFile(%q) succeeded", rev)
		}
		if _, err := c.Read(ctx, rev, "a.md"); err == nil {
			t.Errorf("Read(%q) succeeded", rev)
		}
		if _, err := c.Index(ctx, rev); err == nil {
			t.Errorf("Index(%q) succeeded", rev)
		}
		if _, err := c.Diff(ctx, rev, r.Revision); err == nil {
			t.Errorf("Diff(%q, head) succeeded", rev)
		}
		if _, err := c.Diff(ctx, r.Revision, rev); err == nil {
			t.Errorf("Diff(head, %q) succeeded", rev)
		}
		if _, err := c.Revert(ctx, rev, "a.md", memory.Meta{}); err == nil {
			t.Errorf("Revert(%q) succeeded", rev)
		}
	}
	if _, err := st.Commit(ctx, demo, "not-a-hash", []memory.Change{put("b.md", "b\n")}, memory.Meta{}); err == nil {
		t.Error("Commit with a malformed base succeeded")
	}
	// A base that no longer exists (squashed away) is checked against an empty
	// base: a file that exists conflicts.
	if res, err := st.Commit(ctx, demo, unknown, []memory.Change{put("a.md", "other\n")}, memory.Meta{Session: "old"}); !errors.Is(err, memory.ErrConflict) || res != nil {
		t.Errorf("Commit with a vanished base = %+v, %v", res, err)
	}
	if _, err := c.ReadFile(ctx, "", "missing.md"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("ReadFile missing: %v", err)
	}
	if _, err := c.Read(ctx, "", "missing.md"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Read missing: %v", err)
	}
	if _, err := c.Revert(ctx, r.Revision, "../x.md", memory.Meta{}); err == nil {
		t.Fatal("Revert of a bad path succeeded")
	}
	if _, err := c.Maintain(ctx, memory.Retention{KeepDays: -1}); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("negative retention: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Log(canceled, "", 5); err == nil {
		t.Error("Log on a canceled context succeeded")
	}
	if _, err := c.Maintain(canceled, memory.Retention{KeepRevisions: 1}); err == nil {
		t.Error("Maintain on a canceled context succeeded")
	}
	if _, err := st.Commit(canceled, demo, "", []memory.Change{put("c.md", "c\n")}, memory.Meta{}); err == nil {
		t.Error("Commit on a canceled context succeeded")
	}
	if _, err := st.Commit(ctx, memory.Scope{"Bad"}, "", nil, memory.Meta{}); !errors.Is(err, memory.ErrInvalidScope) {
		t.Errorf("Commit to a bad scope: %v", err)
	}
	if _, err := st.Commit(ctx, demo, "", []memory.Change{{Op: memory.ChangeOp("move"), Path: "a.md"}}, memory.Meta{}); err == nil {
		t.Error("Commit with an unknown op succeeded")
	}
	if _, err := st.Commit(ctx, demo, "", []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte("x"), Base: "zz"}}, memory.Meta{}); !errors.Is(err, memory.ErrInvalidOption) {
		t.Errorf("Commit with a bad change base: %v", err)
	}
}

func TestBadFrontmatter(t *testing.T) {
	t.Parallel()
	bad := []string{
		"---\nname: a\n",                        // unterminated block
		"---\n: x\n---\n",                       // empty key
		"---\nname\n---\n",                      // no colon
		"---\nname: a\nname: b\n---\n",          // duplicate key
		"---\nname: [a, b\n---\n",               // unterminated list
		"---\nname: {a: b\n---\n",               // unterminated map
		"---\nname: [a] x\n---\n",               // text after bracket
		"---\nname: \"a\n---\n",                 // unterminated quote
		"---\nname: 'a\n---\n",                  // unterminated single quote
		"---\nname: \"a\" x\n---\n",             // text after quote
		"---\nname: \"a\\\n---\n",               // unterminated escape
		"---\nname: \"\\x4\"\n---\n",            // short \x
		"---\nname: \"\\xzz\"\n---\n",           // bad \x
		"---\nname: \"\\q\"\n---\n",             // unsupported escape
		"---\nname: &anchor a\n---\n",           // anchor
		"---\nname: !tag a\n---\n",              // tag
		"---\nname: |\n  a\n---\n",              // block scalar
		"---\nname: a: b\n---\n",                // ": " in plain
		"---\ntags: [a]b]\n---\n",               // bracket in item
		"---\n  indented: a\n---\n",             // indented top level
		"---\nmetadata:\n  a:\n    b: c\n---\n", // nested too deep
		"---\ntags:\n- a\n  - b\n---\n",         // bad list indent
		"---\npinned: maybe\n---\n",             // bad bool
		"---\nexpires: tomorrow\n---\n",         // bad date
		"---\nmetadata: x\n---\n",               // metadata not a map
		"---\nname: [a]\n---\n",                 // name not a scalar
	}
	for _, src := range bad {
		if _, err := memory.ParseNote("n.md", []byte(src)); !errors.Is(err, memory.ErrInvalidNote) {
			t.Errorf("ParseNote(%q) = %v, want ErrInvalidNote", src, err)
		}
	}
	good := map[string]string{
		"---\nname: \"a\\\\b\\\"c\\/d\\n\\t\\r\\x41\"\n---\n": "a\\b\"c/d\n\t\rA",
		"---\nname: 'it''s'\n---\n":                           "it's",
		"---\n# comment\n\nname: x # trailing\n---\n":         "x",
	}
	for src, want := range good {
		n, err := memory.ParseNote("n.md", []byte(src))
		if err != nil || n.Name != want {
			t.Errorf("ParseNote(%q) = %q, %v, want %q", src, n.Name, err, want)
			continue
		}
		n.Name += "!"
		if _, err := memory.ParseNote("n.md", n.Marshal()); err != nil {
			t.Errorf("re-parse of %q: %v", n.Marshal(), err)
		}
	}
}
