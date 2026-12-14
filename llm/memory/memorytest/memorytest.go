package memorytest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// Backend is one backend under test. Blobs and Heads may be the same value
// or different ones (such as objstore blobs with Dir heads).
type Backend struct {
	Blobs memory.Blobs
	Heads memory.Heads
	// Other, when set, returns another Backend over the same storage, as a
	// second process would open it (a second Dir on the same root, a second
	// database connection pool). The race cases then spread their workers
	// over both, so that cross-process locking is exercised too.
	Other func() Backend
}

// other returns b.Other() or b.
func (b Backend) other() Backend {
	if b.Other == nil {
		return b
	}
	return b.Other()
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
		{"blobs/touch", blobsTouch},
		{"blobs/touch-delete-race", blobsTouchDeleteRace},
		{"heads/swap", headsSwap},
		{"heads/scopes", headsScopes},
		{"heads/race", headsRace},
		{"store/concurrent-sessions", storeConcurrentSessions},
		{"store/concurrent-sessions-strict", storeConcurrentSessionsStrict},
		{"store/stale-writes", storeStaleWrites},
		{"store/idempotent", storeIdempotent},
		{"store/maintain", storeMaintain},
		{"store/maintain-commit-race", storeMaintainCommitRace},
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
	now := time.Now()
	for s := range want {
		if ok, err := l.Delete(ctx, sc, s, now); err != nil || !ok {
			t.Fatalf("Delete = %v, %v; want true", ok, err)
		}
		if ok, err := l.Delete(ctx, sc, s, now); err != nil || ok {
			t.Fatalf("Delete missing = %v, %v; want false", ok, err)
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

func blobsTouch(t caseT, b Backend) {
	l, ok := b.Blobs.(memory.BlobLister)
	if !ok {
		t.Skip("blobs do not implement BlobLister")
	}
	ctx := t.Context()
	sc := memory.MustParseScope("demo/touch")
	data := []byte("touched")
	s := sum(data)
	t1 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := l.Touch(ctx, sc, s, t1); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Touch of a missing sum: %v, want ErrNotFound", err)
	}
	if err := b.Blobs.Put(ctx, sc, s, data); err != nil {
		t.Fatal(err)
	}
	if err := l.Touch(ctx, sc, s, t1); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	if err := l.Touch(ctx, sc, s, t1.Add(-time.Hour)); err != nil {
		t.Fatalf("Touch with an older time: %v", err)
	}
	if ok, err := l.Delete(ctx, sc, s, t1); err != nil || ok {
		t.Fatalf("Delete before the touch time = %v, %v; want kept", ok, err)
	}
	if got, err := b.Blobs.Get(ctx, sc, s); err != nil || string(got) != "touched" {
		t.Fatalf("Get after a refused Delete = %q, %v", got, err)
	}
	if ok, err := l.Delete(ctx, sc, s, t1.Add(time.Second)); err != nil || !ok {
		t.Fatalf("Delete after the touch time = %v, %v; want deleted", ok, err)
	}
	if err := l.Touch(ctx, sc, s, t1); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Touch after Delete: %v, want ErrNotFound", err)
	}
}

// blobsTouchDeleteRace runs Touch (putting again on ErrNotFound, as the
// store does) against Delete with an earlier cutoff: every object whose
// touch succeeded must survive.
func blobsTouchDeleteRace(t caseT, b Backend) {
	l, ok := b.Blobs.(memory.BlobLister)
	if !ok {
		t.Skip("blobs do not implement BlobLister")
	}
	ctx := t.Context()
	sc := memory.MustParseScope("demo/race")
	cutoff := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	const n = 40
	data := make([][]byte, n)
	for i := range data {
		data[i] = []byte(fmt.Sprintf("object %d", i))
		if err := b.Blobs.Put(ctx, sc, sum(data[i]), data[i]); err != nil {
			t.Fatal(err)
		}
	}
	ob := b.other()
	ol, ok := ob.Blobs.(memory.BlobLister)
	if !ok {
		t.Fatal("Other() blobs do not implement BlobLister")
	}
	var wg sync.WaitGroup
	for round := range 3 {
		wg.Go(func() {
			for i := range data {
				if _, err := ol.Delete(ctx, sc, sum(data[(i+round)%n]), cutoff); err != nil {
					t.Errorf("Delete: %v", err)
					return
				}
			}
		})
	}
	wg.Go(func() {
		for i := range data {
			for {
				err := l.Touch(ctx, sc, sum(data[i]), cutoff)
				if err == nil {
					break
				}
				if !errors.Is(err, memory.ErrNotFound) {
					t.Errorf("Touch: %v", err)
					return
				}
				if err := b.Blobs.Put(ctx, sc, sum(data[i]), data[i]); err != nil {
					t.Errorf("Put: %v", err)
					return
				}
			}
		}
	})
	wg.Wait()
	for i := range data {
		if got, err := b.Blobs.Get(ctx, sc, sum(data[i])); err != nil || !bytes.Equal(got, data[i]) {
			t.Fatalf("object %d after the race = %q, %v", i, got, err)
		}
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
	ob := b.other()
	for w := range workers {
		h := b.Heads
		if w%2 == 1 {
			h = ob.Heads
		}
		wg.Go(func() {
			for i := 0; i < each; {
				cur, err := h.Head(ctx, sc)
				if err != nil {
					t.Errorf("Head: %v", err)
					return
				}
				next := fmt.Sprintf("%d-%d-%s", w, i, cur)
				if len(next) > 64 {
					next = next[:64]
				}
				next = fmt.Sprintf("%x", sha256.Sum256([]byte(next)))
				err = h.Swap(ctx, sc, cur, next)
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

func newStore(t caseT, b Backend, opts ...memory.Option) *memory.Store {
	st, err := memory.New(b.Blobs, b.Heads, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// storeConcurrentSessions opens many API sessions on one collection (half
// of them through Other when set); each writes its own note and appends a
// line to a shared note, and all commit at once, with the default retries.
// Every own note must land, and every appended line must survive in the
// shared note or a conflict sibling of it.
func storeConcurrentSessions(t caseT, b Backend) {
	ctx := t.Context()
	st := newStore(t, b)
	st2 := newStore(t, b.other())
	sc := memory.MustParseScope("demo/sessions")
	if _, err := st.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: "shared.md", Data: []byte("# Shared\n")}}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	const n = 12
	sessions := make([]*memory.Session, n)
	for i := range sessions {
		repo := st
		if i%2 == 1 {
			repo = st2
		}
		s, err := repo.OpenSession(ctx, memory.SessionSpec{ID: fmt.Sprintf("s%02d", i), Mounts: []memory.Mount{{Scope: sc, Write: true}}})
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

// storeConcurrentSessionsStrict opens many API sessions on one collection (half
// of them through Other when set); each writes its own note and appends a
// line to a shared note, and all commit at once, with the default retries.
// Every own note must land, and every appended line must survive in the
// shared note: a commit that finds the note changed is rejected with
// [memory.ErrConflict], and its session reads the current note, appends its
// line again and retries.
func storeConcurrentSessionsStrict(t caseT, b Backend) {
	ctx := t.Context()
	st := newStore(t, b, memory.WithRejectStale())
	st2 := newStore(t, b.other(), memory.WithRejectStale())
	sc := memory.MustParseScope("demo/sessions")
	if _, err := st.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: "shared.md", Data: []byte("# Shared\n")}}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	const n = 12
	sessions := make([]*memory.Session, n)
	for i := range sessions {
		repo := st
		if i%2 == 1 {
			repo = st2
		}
		s, err := repo.OpenSession(ctx, memory.SessionSpec{ID: fmt.Sprintf("s%02d", i), Mounts: []memory.Mount{{Scope: sc, Write: true}}})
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
	for i, s := range sessions {
		wg.Go(func() {
			// Every rejected attempt means another session's commit landed,
			// so n attempts always suffice: no timing is involved.
			for range n + 1 {
				_, err := s.Commit(ctx, "test")
				if !errors.Is(err, memory.ErrConflict) {
					if err != nil {
						t.Errorf("Commit %s: %v", s.ID(), err)
					}
					return
				}
				cur, err := s.ReadHead(ctx, sc, "shared.md")
				if err != nil {
					t.Errorf("ReadHead %s: %v", s.ID(), err)
					return
				}
				cur.Body += fmt.Sprintf("line from %02d\n", i)
				if err := s.Write(sc, cur); err != nil {
					t.Errorf("Write %s: %v", s.ID(), err)
					return
				}
				if err := s.Resolve(ctx, sc, "shared.md"); err != nil {
					t.Errorf("Resolve %s: %v", s.ID(), err)
					return
				}
			}
			t.Errorf("session %s never got through", s.ID())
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
		if strings.Contains(f.Path, "~") {
			t.Errorf("sibling note %s written", f.Path)
		}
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

// storeStaleWrites: writers (half of them through another Store over the
// same storage) all commit a change to one note from the same base
// revision. Exactly one wins, every other one is rejected with ErrConflict,
// and a loser's retry on top of the winner's version succeeds.
func storeStaleWrites(t caseT, b Backend) {
	ctx := t.Context()
	st := newStore(t, b, memory.WithRejectStale())
	st2 := newStore(t, b.other(), memory.WithRejectStale())
	sc := memory.MustParseScope("demo/stale")
	put := func(s string) []memory.Change {
		return []memory.Change{{Op: memory.OpPut, Path: "n.md", Data: []byte(s)}}
	}
	r0, err := st.Commit(ctx, sc, "", put("base\n"), memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		repo := st
		if i%2 == 1 {
			repo = st2
		}
		wg.Go(func() {
			_, errs[i] = repo.Commit(ctx, sc, r0.Revision, put(fmt.Sprintf("writer %d\n", i)), memory.Meta{Session: fmt.Sprintf("w%d", i)})
		})
	}
	wg.Wait()
	won := -1
	for i, err := range errs {
		switch {
		case err == nil && won < 0:
			won = i
		case err == nil:
			t.Fatalf("writers %d and %d both won", won, i)
		case !errors.Is(err, memory.ErrConflict):
			t.Fatalf("writer %d: %v, want ErrConflict", i, err)
		}
	}
	if won < 0 {
		t.Fatal("no writer won")
	}
	c := st.Collection(sc)
	snap, err := c.Snapshot(ctx, "")
	if err != nil || len(snap.Files) != 1 {
		t.Fatalf("files = %+v, %v; want only n.md", snap, err)
	}
	data, err := c.ReadFile(ctx, "", "n.md")
	if err != nil || string(data) != fmt.Sprintf("writer %d\n", won) {
		t.Fatalf("n.md = %q, %v", data, err)
	}
	loser := (won + 1) % n
	var ce *memory.ConflictError
	if !errors.As(errs[loser], &ce) || len(ce.Conflicts) != 1 || ce.Conflicts[0].Path != "n.md" {
		t.Fatalf("loser error = %v", errs[loser])
	}
	if _, err := st2.Commit(ctx, sc, ce.Revision, put("retry\n"), memory.Meta{}); err != nil {
		t.Fatalf("retry after re-read: %v", err)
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

// hookLister calls hook once, from the middle of the first List.
type hookLister struct {
	memory.Blobs
	l    memory.BlobLister
	once sync.Once
	hook func()
}

// List implements [memory.BlobLister], calling the hook once.
func (h *hookLister) List(ctx context.Context, sc memory.Scope) iter.Seq2[[32]byte, error] {
	return func(yield func([32]byte, error) bool) {
		first := true
		for s, err := range h.l.List(ctx, sc) {
			if first {
				first = false
				h.once.Do(h.hook)
			}
			if !yield(s, err) {
				return
			}
		}
	}
}

// Touch implements [memory.BlobLister].
func (h *hookLister) Touch(ctx context.Context, sc memory.Scope, s [32]byte, at time.Time) error {
	return h.l.Touch(ctx, sc, s, at)
}

// Delete implements [memory.BlobLister].
func (h *hookLister) Delete(ctx context.Context, sc memory.Scope, s [32]byte, before time.Time) (bool, error) {
	return h.l.Delete(ctx, sc, s, before)
}

// storeMaintainCommitRace brings deleted content back while Maintain is
// collecting it: a note is deleted and its content becomes pending garbage;
// after the grace period, a commit re-creates the same content in the
// middle of Maintain's listing. The content must survive.
func storeMaintainCommitRace(t caseT, b Backend) {
	l, ok := b.Blobs.(memory.BlobLister)
	if !ok {
		t.Skip("blobs do not implement BlobLister")
	}
	ctx := t.Context()
	var mu sync.Mutex
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	hl := &hookLister{Blobs: b.Blobs, l: l}
	st := newStore(t, Backend{Blobs: hl, Heads: b.Heads}, memory.WithClock(clock))
	sc := memory.MustParseScope("demo/gc")
	c := st.Collection(sc)
	content := []byte("comes back\n")
	r1, err := st.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: content}}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := st.Commit(ctx, sc, r1.Revision, []memory.Change{{Op: memory.OpDelete, Path: "a.md"}}, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	hl.once.Do(func() {}) // no hook for the first run
	if _, err := c.Maintain(ctx, memory.Retention{KeepRevisions: 1, Grace: time.Hour}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()
	hl.once = sync.Once{}
	hl.hook = func() {
		if _, err := st.Commit(ctx, sc, r2.Revision, []memory.Change{{Op: memory.OpPut, Path: "b.md", Data: content}}, memory.Meta{}); err != nil {
			t.Errorf("commit during Maintain: %v", err)
		}
	}
	rep, err := c.Maintain(ctx, memory.Retention{Grace: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted == 0 {
		t.Errorf("Maintain deleted nothing: %+v", rep)
	}
	got, err := c.ReadFile(ctx, "", "b.md")
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("b.md after Maintain = %q, %v; the commit's content was collected", got, err)
	}
}
