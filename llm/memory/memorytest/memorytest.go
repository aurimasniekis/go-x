package memorytest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// Backend is one backend under test. Blobs and Heads may be the same value
// or different ones (such as objstore blobs with Dir heads).
type Backend struct {
	Blobs memory.Blobs
	Heads memory.Heads
}

type caseT struct{ *testing.T }

// Run runs the conformance suite against backends made by newBackend.
func Run(t *testing.T, newBackend func(t *testing.T) Backend) {
	t.Helper()
	cases := []struct {
		name string
		fn   func(t caseT, b Backend)
	}{
		{"blobs/put-get", blobsPutGet},
		{"blobs/missing", blobsMissing},
		{"blobs/scopes", blobsScopes},
		{"blobs/canceled", blobsCanceled},
		{"blobs/list-delete", blobsListDelete},
		{"heads/swap", headsSwap},
		{"heads/scopes", headsScopes},
		{"heads/race", headsRace},
		{"store/concurrent-sessions", storeConcurrentSessions},
		{"store/idempotent", storeIdempotent},
		{"store/maintain", storeMaintain},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.fn(caseT{t}, newBackend(t))
		})
	}
}

func sum(data []byte) [32]byte { return sha256.Sum256(data) }

func blobsPutGet(t caseT, b Backend) {
	ctx := t.Context()
	sc := memory.MustParseScope("demo/a")
	data := []byte("hello\n")
	s := sum(data)
	if err := b.Blobs.Put(ctx, sc, s, data); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := b.Blobs.Put(ctx, sc, s, data); err != nil {
		t.Fatalf("second Put: %v", err)
	}
	data[0] = 'X'
	got, err := b.Blobs.Get(ctx, sc, s)
	if err != nil || string(got) != "hello\n" {
		t.Fatalf("Get = %q, %v; want hello", got, err)
	}
	got[0] = 'Y'
	again, err := b.Blobs.Get(ctx, sc, s)
	if err != nil || string(again) != "hello\n" {
		t.Fatalf("Get after modifying a result = %q, %v", again, err)
	}
	empty := []byte{}
	if err := b.Blobs.Put(ctx, sc, sum(empty), empty); err != nil {
		t.Fatalf("Put empty: %v", err)
	}
	if got, err := b.Blobs.Get(ctx, sc, sum(empty)); err != nil || len(got) != 0 {
		t.Fatalf("Get empty = %q, %v", got, err)
	}
}

func blobsMissing(t caseT, b Backend) {
	_, err := b.Blobs.Get(t.Context(), memory.MustParseScope("demo"), sum([]byte("nope")))
	if !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Get missing: %v, want ErrNotFound", err)
	}
}

func blobsScopes(t caseT, b Backend) {
	ctx := t.Context()
	data := []byte("x")
	if err := b.Blobs.Put(ctx, memory.MustParseScope("a/b"), sum(data), data); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"a", "a/b/c", "b"} {
		if _, err := b.Blobs.Get(ctx, memory.MustParseScope(other), sum(data)); !errors.Is(err, memory.ErrNotFound) {
			t.Fatalf("Get in %s: %v, want ErrNotFound", other, err)
		}
	}
}

func blobsCanceled(t caseT, b Backend) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	data := []byte("x")
	if err := b.Blobs.Put(ctx, memory.MustParseScope("demo"), sum(data), data); err == nil {
		t.Fatal("Put with a canceled context succeeded")
	}
}

func blobsListDelete(t caseT, b Backend) {
	l, ok := b.Blobs.(memory.BlobLister)
	if !ok {
		t.Skip("blobs do not implement BlobLister")
	}
	ctx := t.Context()
	sc := memory.MustParseScope("demo/list")
	want := map[[32]byte]bool{}
	for i := range 5 {
		d := []byte(fmt.Sprintf("blob %d", i))
		want[sum(d)] = true
		if err := b.Blobs.Put(ctx, sc, sum(d), d); err != nil {
			t.Fatal(err)
		}
	}
	other := []byte("other scope")
	if err := b.Blobs.Put(ctx, memory.MustParseScope("demo/list/nested"), sum(other), other); err != nil {
		t.Fatal(err)
	}
	got := map[[32]byte]bool{}
	for s, err := range l.List(ctx, sc) {
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		got[s] = true
	}
	if len(got) != len(want) {
		t.Fatalf("List returned %d sums, want %d", len(got), len(want))
	}
	for s := range want {
		if !got[s] {
			t.Fatalf("List misses %x", s)
		}
	}
	for s := range want {
		if err := l.Delete(ctx, sc, s); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if err := l.Delete(ctx, sc, s); err != nil {
			t.Fatalf("Delete missing: %v", err)
		}
		if _, err := b.Blobs.Get(ctx, sc, s); !errors.Is(err, memory.ErrNotFound) {
			t.Fatalf("Get after Delete: %v", err)
		}
	}
	for _, err := range l.List(ctx, sc) {
		if err != nil {
			t.Fatal(err)
		}
		t.Fatal("List after deleting everything yielded a sum")
	}
}

func headsSwap(t caseT, b Backend) {
	ctx := t.Context()
	sc := memory.MustParseScope("demo")
	if h, err := b.Heads.Head(ctx, sc); err != nil || h != "" {
		t.Fatalf("Head of a new scope = %q, %v", h, err)
	}
	r1, r2 := strings.Repeat("1", 64), strings.Repeat("2", 64)
	if err := b.Heads.Swap(ctx, sc, r1, r2); !errors.Is(err, memory.ErrHeadMoved) {
		t.Fatalf("Swap from a wrong old: %v, want ErrHeadMoved", err)
	}
	if err := b.Heads.Swap(ctx, sc, "", r1); err != nil {
		t.Fatalf("Swap from none: %v", err)
	}
	if err := b.Heads.Swap(ctx, sc, "", r2); !errors.Is(err, memory.ErrHeadMoved) {
		t.Fatalf("second Swap from none: %v, want ErrHeadMoved", err)
	}
	if err := b.Heads.Swap(ctx, sc, r2, r1); !errors.Is(err, memory.ErrHeadMoved) {
		t.Fatalf("Swap from a wrong old: %v, want ErrHeadMoved", err)
	}
	if err := b.Heads.Swap(ctx, sc, r1, r2); err != nil {
		t.Fatalf("Swap: %v", err)
	}
	if h, err := b.Heads.Head(ctx, sc); err != nil || h != r2 {
		t.Fatalf("Head = %q, %v; want %q", h, err, r2)
	}
}

func headsScopes(t caseT, b Backend) {
	ctx := t.Context()
	r := strings.Repeat("a", 64)
	reserved := memory.Scope{"demo", ".gc"}
	for _, sc := range []memory.Scope{memory.MustParseScope("demo"), memory.MustParseScope("demo/x"), reserved} {
		if err := b.Heads.Swap(ctx, sc, "", r+sc.String()); err != nil {
			t.Fatalf("Swap %s: %v", sc, err)
		}
	}
	for _, sc := range []memory.Scope{memory.MustParseScope("demo"), memory.MustParseScope("demo/x"), reserved} {
		if h, err := b.Heads.Head(ctx, sc); err != nil || h != r+sc.String() {
			t.Fatalf("Head %s = %q, %v", sc, h, err)
		}
	}
}

func headsRace(t caseT, b Backend) {
	ctx := t.Context()
	sc := memory.MustParseScope("race")
	const workers, each = 8, 20
	var mu sync.Mutex
	seen := map[string]bool{}
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := 0; i < each; {
				cur, err := b.Heads.Head(ctx, sc)
				if err != nil {
					t.Errorf("Head: %v", err)
					return
				}
				next := fmt.Sprintf("%d-%d-%s", w, i, cur)
				if len(next) > 64 {
					next = next[:64]
				}
				next = fmt.Sprintf("%x", sha256.Sum256([]byte(next)))
				err = b.Heads.Swap(ctx, sc, cur, next)
				if errors.Is(err, memory.ErrHeadMoved) {
					continue
				}
				if err != nil {
					t.Errorf("Swap: %v", err)
					return
				}
				mu.Lock()
				if seen[cur] {
					t.Errorf("two swaps from %q succeeded", cur)
				}
				seen[cur] = true
				mu.Unlock()
				i++
			}
		})
	}
	wg.Wait()
	if len(seen) != workers*each {
		t.Fatalf("%d successful swaps, want %d", len(seen), workers*each)
	}
}

func newStore(t caseT, b Backend) *memory.Store {
	st, err := memory.New(b.Blobs, b.Heads, memory.WithRetries(1000))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// storeConcurrentSessions opens many API sessions on one collection; each
// writes its own note and appends a line to a shared note, and all commit
// at once. Every own note must land, and every appended line must survive in
// the shared note or a conflict sibling of it.
func storeConcurrentSessions(t caseT, b Backend) {
	ctx := t.Context()
	st := newStore(t, b)
	sc := memory.MustParseScope("demo/sessions")
	if _, err := st.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: "shared.md", Data: []byte("# Shared\n")}}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	const n = 12
	sessions := make([]*memory.Session, n)
	for i := range sessions {
		s, err := st.OpenSession(ctx, memory.SessionSpec{ID: fmt.Sprintf("s%02d", i), Mounts: []memory.Mount{{Scope: sc, Write: true}}})
		if err != nil {
			t.Fatal(err)
		}
		sessions[i] = s
		own := &memory.Note{Path: fmt.Sprintf("own/%02d.md", i), Description: "note", Body: fmt.Sprintf("fact %d\n", i)}
		if err := s.Write(sc, own); err != nil {
			t.Fatal(err)
		}
		shared, err := s.Read(sc, "shared.md")
		if err != nil {
			t.Fatal(err)
		}
		shared.Body += fmt.Sprintf("line from %02d\n", i)
		if err := s.Write(sc, shared); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Go(func() {
			if _, err := s.Commit(ctx, "test"); err != nil {
				t.Errorf("Commit %s: %v", s.ID(), err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	c := st.Collection(sc)
	snap, err := c.Snapshot(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var all bytes.Buffer
	files := map[string]bool{}
	for _, f := range snap.Files {
		files[f.Path] = true
		if strings.HasPrefix(f.Path, "shared") {
			data, err := c.ReadFile(ctx, "", f.Path)
			if err != nil {
				t.Fatal(err)
			}
			all.Write(data)
		}
	}
	for i := range n {
		if !files[fmt.Sprintf("own/%02d.md", i)] {
			t.Errorf("own/%02d.md missing", i)
		}
		if !strings.Contains(all.String(), fmt.Sprintf("line from %02d\n", i)) {
			t.Errorf("line from %02d lost", i)
		}
	}
	log, err := c.Log(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != n+1 {
		t.Errorf("history has %d revisions, want %d", len(log), n+1)
	}
	for i := 1; i < len(log); i++ {
		if log[i-1].Parent != log[i].Hash {
			t.Fatalf("history is not linear at %d", i)
		}
	}
}

func storeIdempotent(t caseT, b Backend) {
	ctx := t.Context()
	st := newStore(t, b)
	sc := memory.MustParseScope("demo/idem")
	ch := []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte("a\n")}}
	r1, err := st.Commit(ctx, sc, "", ch, memory.Meta{Key: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := st.Commit(ctx, sc, "", ch, memory.Meta{Key: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Replayed || r2.Revision != r1.Revision {
		t.Fatalf("retry = %+v, want a replay of %s", r2, r1.Revision)
	}
}

func storeMaintain(t caseT, b Backend) {
	if _, ok := b.Blobs.(memory.BlobLister); !ok {
		t.Skip("blobs do not implement BlobLister")
	}
	ctx := t.Context()
	st := newStore(t, b)
	sc := memory.MustParseScope("demo/maintain")
	head := ""
	for i := range 10 {
		r, err := st.Commit(ctx, sc, head, []memory.Change{{Op: memory.OpPut, Path: "n.md", Data: []byte(fmt.Sprintf("v%d\n", i))}}, memory.Meta{})
		if err != nil {
			t.Fatal(err)
		}
		head = r.Revision
	}
	c := st.Collection(sc)
	rep, err := c.Maintain(ctx, memory.Retention{KeepRevisions: 3, Grace: -1})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Squashed != 7 || rep.Revisions != 3 || rep.Deleted == 0 || !rep.Collected {
		t.Fatalf("Maintain = %+v", rep)
	}
	data, err := c.ReadFile(ctx, "", "n.md")
	if err != nil || string(data) != "v9\n" {
		t.Fatalf("head content after Maintain = %q, %v", data, err)
	}
	log, err := c.Log(ctx, "", 0)
	if err != nil || len(log) != 3 {
		t.Fatalf("Log after Maintain: %d revisions, %v", len(log), err)
	}
	if _, err := st.Commit(ctx, sc, head, []memory.Change{{Op: memory.OpPut, Path: "m.md", Data: []byte("m\n")}}, memory.Meta{}); err != nil {
		t.Fatalf("commit on a squashed base: %v", err)
	}
}
