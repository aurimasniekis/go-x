package memory_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/objstore"
)

// P1: a delete landing between ReadHead and Resolve (API mode).
func TestStrictDeleteBetweenReadHeadAndResolve(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := strictStore(t)
	r0 := commit(t, st, "", put("n.md", "1\n"))
	s, err := st.OpenSession(ctx, memory.SessionSpec{ID: "pdel", Mounts: []memory.Mount{{Scope: demo, Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	r1 := commit(t, st, r0.Revision, put("n.md", "1\n2\n"))
	if err := s.Write(demo, &memory.Note{Path: "n.md", Body: "mine\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(ctx, "first"); !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("first: %v", err)
	}
	cur, err := s.ReadHead(ctx, demo, "n.md")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, st, r1.Revision, del("n.md")) // lands after ReadHead
	if err := s.Write(demo, &memory.Note{Path: "n.md", Body: cur.Body + "mine\n"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve(ctx, demo, "n.md"); err != nil {
		t.Fatal(err)
	}
	_, err = s.Commit(ctx, "second")
	if !errors.Is(err, memory.ErrConflict) {
		t.Errorf("a delete that landed between ReadHead and Resolve was overwritten: err=%v files=%q", err, files(t, st))
	}
}

// P1b: same in folder mode.
func TestStrictDeleteBetweenReadHeadAndResolveFolder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := strictDirStore(t)
	r0 := commit2(t, st, role, "", put("n.md", "1\n"))
	s, err := st.OpenSession(ctx, spec(t, "pdelf"))
	if err != nil {
		t.Fatal(err)
	}
	r1 := commit2(t, st, role, r0, put("n.md", "1\n2\n"))
	writeFile(t, s.Path(role)+"/n.md", "mine\n")
	if _, err := s.Commit(ctx, "first"); !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("first: %v", err)
	}
	cur, err := s.ReadHead(ctx, role, "n.md")
	if err != nil {
		t.Fatal(err)
	}
	commit2(t, st, role, r1, del("n.md"))
	writeFile(t, s.Path(role)+"/n.md", cur.Body+"mine\n")
	if err := s.Resolve(ctx, role, "n.md"); err != nil {
		t.Fatal(err)
	}
	_, err = s.Commit(ctx, "second")
	if !errors.Is(err, memory.ErrConflict) {
		t.Errorf("a delete that landed between ReadHead and Resolve was overwritten: err=%v files=%q", err, files2(t, st, role))
	}
}

// P5: ReadHead memory is lost when the session is resumed (process restart).
func TestStrictResumeKeepsReadHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := strictDirStore(t)
	r0 := commit2(t, st, role, "", put("n.md", "1\n"))
	sp := spec(t, "presume")
	s, err := st.OpenSession(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	r1 := commit2(t, st, role, r0, put("n.md", "1\n2\n"))
	writeFile(t, s.Path(role)+"/n.md", "mine\n")
	if _, err := s.Commit(ctx, "first"); !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("first: %v", err)
	}
	cur, err := s.ReadHead(ctx, role, "n.md")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, s.Path(role)+"/n.md", cur.Body+"mine\n")
	// process restarts here
	s2, err := st.OpenSession(ctx, sp)
	if s2 == nil || (err != nil && !errors.Is(err, memory.ErrConflict)) {
		t.Fatalf("resume: session=%v err=%v", s2 != nil, err)
	}
	commit2(t, st, role, r1, put("n.md", "1\n2\n3\n"))
	if err := s2.Resolve(ctx, role, "n.md"); err != nil {
		t.Fatal(err)
	}
	_, err = s2.Commit(ctx, "second")
	if !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("after resume: err=%v files=%q; want a conflict (the ReadHead version must survive a resume)", err, files2(t, st, role))
	}
}

func commit2(t *testing.T, st *memory.Store, sc memory.Scope, base string, ch ...memory.Change) string {
	t.Helper()
	r, err := st.Commit(t.Context(), sc, base, ch, memory.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	return r.Revision
}

type probeBackend struct {
	name string
	mk   func(t *testing.T) (memory.Blobs, memory.Heads, func() (memory.Blobs, memory.Heads))
}

func probeBackends() []probeBackend {
	return []probeBackend{
		{"memory", func(t *testing.T) (memory.Blobs, memory.Heads, func() (memory.Blobs, memory.Heads)) {
			t.Helper()
			m := memory.NewMemory()
			return m, m, func() (memory.Blobs, memory.Heads) { return m, m }
		}},
		{"dir2", func(t *testing.T) (memory.Blobs, memory.Heads, func() (memory.Blobs, memory.Heads)) {
			t.Helper()
			root := t.TempDir() + "/store"
			open := func() (memory.Blobs, memory.Heads) {
				d, err := memory.NewDir(root)
				if err != nil {
					t.Fatal(err)
				}
				return d, d
			}
			b, h := open()
			return b, h, open
		}},
		{"objstore", func(t *testing.T) (memory.Blobs, memory.Heads, func() (memory.Blobs, memory.Heads)) {
			t.Helper()
			local, err := objstore.NewLocal(t.TempDir() + "/objects")
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir() + "/heads"
			ob := newObjstoreBlobs(t, local)
			open := func() (memory.Blobs, memory.Heads) {
				d, err := memory.NewDir(root)
				if err != nil {
					t.Fatal(err)
				}
				return ob, d
			}
			b, h := open()
			return b, h, open
		}},
		{"sql", func(t *testing.T) (memory.Blobs, memory.Heads, func() (memory.Blobs, memory.Heads)) {
			t.Helper()
			s := newSQL(t)
			return s, s, func() (memory.Blobs, memory.Heads) { return s, s }
		}},
	}
}

// P2: overlapping multi-file commits from one base: A{a,b} B{b,c} C{c,a} pairwise overlap -> exactly one wins,
// D{d} disjoint -> always wins; winner's files land together (no torn state).
func TestStrictMultiFileRace(t *testing.T) {
	t.Parallel()
	for _, pb := range probeBackends() {
		t.Run(pb.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			b, h, open := pb.mk(t)
			st, err := memory.New(b, h, memory.WithRejectStale(), memory.WithRetries(1000))
			if err != nil {
				t.Fatal(err)
			}
			b2, h2 := open()
			st2, err := memory.New(b2, h2, memory.WithRejectStale(), memory.WithRetries(1000))
			if err != nil {
				t.Fatal(err)
			}
			sc := memory.MustParseScope("p/multi")
			r0 := commit2(t, st, sc, "", put("a.md", "a0\n"), put("b.md", "b0\n"), put("c.md", "c0\n"))
			sets := map[string][]string{"A": {"a.md", "b.md"}, "B": {"b.md", "c.md"}, "C": {"c.md", "a.md"}, "D": {"d.md"}}
			var mu sync.Mutex
			res := map[string]error{}
			var wg sync.WaitGroup
			i := 0
			for name, ps := range sets {
				repo := st
				if i%2 == 1 {
					repo = st2
				}
				i++
				wg.Go(func() {
					var ch []memory.Change
					for _, p := range ps {
						ch = append(ch, put(p, name+"\n"))
					}
					_, err := repo.Commit(ctx, sc, r0, ch, memory.Meta{})
					mu.Lock()
					res[name] = err
					mu.Unlock()
				})
			}
			wg.Wait()
			if res["D"] != nil {
				t.Fatalf("disjoint D: %v", res["D"])
			}
			won := ""
			for _, n := range []string{"A", "B", "C"} {
				if res[n] == nil {
					if won != "" {
						t.Fatalf("%s and %s both won", won, n)
					}
					won = n
				} else if !errors.Is(res[n], memory.ErrConflict) {
					t.Fatalf("%s: %v", n, res[n])
				}
			}
			if won == "" {
				t.Fatal("no winner")
			}
			fs := files2(t, st, sc)
			for _, p := range sets[won] {
				if fs[p] != won+"\n" {
					t.Fatalf("torn: %q", fs)
				}
			}
			if fs["d.md"] != "D\n" || len(fs) != 4 {
				t.Fatalf("files %q", fs)
			}
		})
	}
}

// P3: cancellation during the swap leaves nothing half-written and a retry works.
type cancelHeads struct {
	memory.Heads
	cancel func()
}

func (c cancelHeads) Swap(ctx context.Context, sc memory.Scope, old, next string) error {
	c.cancel()
	return c.Heads.Swap(ctx, sc, old, next)
}

func TestStrictCancelAtSwap(t *testing.T) {
	t.Parallel()
	for _, pb := range probeBackends() {
		t.Run(pb.name, func(t *testing.T) {
			t.Parallel()
			b, h, _ := pb.mk(t)
			ctx, cancel := context.WithCancel(t.Context())
			st0, _ := memory.New(b, h, memory.WithRejectStale())
			sc := memory.MustParseScope("p/cancel")
			r0 := commit2(t, st0, sc, "", put("a.md", "a0\n"))
			st, _ := memory.New(b, cancelHeads{h, cancel}, memory.WithRejectStale())
			_, err := st.Commit(ctx, sc, r0, []memory.Change{put("a.md", "a1\n"), put("b.md", "b1\n")}, memory.Meta{})
			fs := files2(t, st0, sc)
			t.Logf("commit err=%v files=%q", err, fs)
			if err != nil && (fs["a.md"] != "a0\n" || len(fs) != 1) {
				t.Fatalf("torn after error: %q", fs)
			}
			if err == nil && (fs["a.md"] != "a1\n" || fs["b.md"] != "b1\n") {
				t.Fatalf("torn after success: %q", fs)
			}
		})
	}
}

// P4: Conflict error contents for many paths and Absent.
func TestStrictConflictContents(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := strictStore(t)
	var ch []memory.Change
	for i := range 7 {
		ch = append(ch, put(fmt.Sprintf("f%d.md", i), "x\n"))
	}
	r0 := commit(t, st, "", ch...)
	var main []memory.Change
	for i := range 7 {
		main = append(main, put(fmt.Sprintf("f%d.md", i), "y\n"))
	}
	main = append(main, del("f6.md"))
	main = main[:6]
	main = append(main, del("f6.md"))
	r1 := commit(t, st, r0.Revision, main...)
	var mine []memory.Change
	for i := range 7 {
		mine = append(mine, put(fmt.Sprintf("f%d.md", i), "z\n"))
	}
	_, err := st.Commit(ctx, demo, r0.Revision, mine, memory.Meta{})
	ce, ok := errors.AsType[*memory.ConflictError](err)
	if !ok {
		t.Fatal(err)
	}
	t.Logf("err=%v rev=%v (head %v) conflicts=%+v", err, ce.Revision, r1.Revision, ce.Conflicts)
	if ce.Revision != r1.Revision || len(ce.Conflicts) != 7 || ce.Conflicts[6].Version != memory.Absent {
		t.Fatal("bad contents")
	}
}
