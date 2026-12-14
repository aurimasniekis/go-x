package dreamer_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// pruneBase runs a dream of ops over a.md and b.md, lets an agent commit
// the edits, then removes the proposal's base revision by maintenance.
func pruneBase(t *testing.T, ops []dreamer.Op, edits ...memory.Change) (*dreamer.Dreamer, *memory.Store, *dreamer.Proposal) {
	t.Helper()
	s := newStore(t)
	seed(t, s, demo, map[string]string{"a.md": note("a", "A", "alpha"), "b.md": note("b", "B", "beta")})
	d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: ops}}))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	head, _ := s.Collection(demo).Head(t.Context())
	if _, err := s.Commit(t.Context(), demo, head, edits, memory.Meta{Session: "agent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Collection(demo).Maintain(t.Context(), memory.Retention{KeepRevisions: 1, Grace: -1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkout(t.Context(), demo, p.Base, nil); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("the base %s was not removed: %v", p.Base, err)
	}
	return d, s, p
}

// TestAcceptPrunedBaseIsStale checks that when maintenance has removed the
// proposal's base, a note edited during review is still not overwritten:
// the stored versions are the exact base of each change.
func TestAcceptPrunedBaseIsStale(t *testing.T) {
	t.Parallel()
	update := []dreamer.Op{{Kind: dreamer.OpUpdate, Path: "a.md", Content: note("a", "A", "dreamed"), Evidence: []dreamer.Ref{{ID: "memory:b.md"}}}}
	put := func(p, c string) memory.Change { return memory.Change{Op: memory.OpPut, Path: p, Data: []byte(c)} }
	t.Run("touched note edited", func(t *testing.T) {
		t.Parallel()
		d, s, p := pruneBase(t, update, put("a.md", note("a", "A", "edited by agent")))
		got, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{})
		if !errors.Is(err, dreamer.ErrStale) {
			t.Fatalf("accept: %v (%+v)", err, got)
		}
		if a, _ := read(t, s, demo, "a.md"); !strings.Contains(a, "edited by agent") {
			t.Fatalf("a.md = %q", a)
		}
		if q, err := d.Proposal(t.Context(), demo, p.ID); err != nil || q.Status != dreamer.StatusOpen {
			t.Fatalf("%+v %v", q, err)
		}
	})
	t.Run("cited note edited", func(t *testing.T) {
		t.Parallel()
		d, s, p := pruneBase(t, update, put("b.md", note("b", "B", "edited by agent")))
		if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{}); err != nil {
			t.Fatalf("accept: %v", err)
		}
		a, _ := read(t, s, demo, "a.md")
		b, _ := read(t, s, demo, "b.md")
		if !strings.Contains(a, "dreamed") || !strings.Contains(b, "edited by agent") {
			t.Fatalf("a.md = %q, b.md = %q", a, b)
		}
	})
	t.Run("created note appeared", func(t *testing.T) {
		t.Parallel()
		create := []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: note("x", "X", "dreamed")}}
		d, s, p := pruneBase(t, create, put("x.md", note("x", "X", "written by agent")), put("b.md", note("b", "B", "edited too")))
		if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{}); !errors.Is(err, dreamer.ErrStale) {
			t.Fatalf("accept: %v", err)
		}
		if x, _ := read(t, s, demo, "x.md"); !strings.Contains(x, "written by agent") {
			t.Fatalf("x.md = %q", x)
		}
	})
	t.Run("versions unknown", func(t *testing.T) {
		t.Parallel()
		// A proposal stored by an earlier version has no stored versions.
		d, _, p := pruneBase(t, update, put("b.md", note("b", "B", "edited by agent")))
		old := *p
		old.BaseBlobs = nil
		if _, _, err := d.Changes(t.Context(), &old); !errors.Is(err, dreamer.ErrStale) {
			t.Fatalf("changes: %v", err)
		}
	})
}

// rivalStateHeads commits, once, a state file of another collection just
// before this dream's state swap: on a merging store that is a clean merge.
type rivalStateHeads struct {
	memory.Heads
	mu    sync.Mutex
	store *memory.Store
	done  bool
}

func (g *rivalStateHeads) Swap(ctx context.Context, scope memory.Scope, old, next string) error {
	g.mu.Lock()
	hit := g.store != nil && !g.done && scope.String() == dreamer.DefaultStateScope
	if hit {
		g.done = true
	}
	s := g.store
	g.mu.Unlock()
	if hit {
		st := memory.Scope{dreamer.DefaultStateScope}
		head, _ := s.Collection(st).Head(ctx)
		if _, err := s.Commit(ctx, st, head, []memory.Change{{Op: memory.OpPut, Path: "project+other/state.json", Data: []byte("{}")}}, memory.Meta{Author: "other"}); err != nil {
			return err
		}
	}
	return g.Heads.Swap(ctx, scope, old, next)
}

// TestMergingStoreErrorComesAfterTheWrite pins what [dreamer.Dreamer.Run]
// documents: a merging store is detected after the state commit landed, so
// the proposal is stored although Run returns ErrInvalidOption.
func TestMergingStoreErrorComesAfterTheWrite(t *testing.T) {
	t.Parallel()
	m := memory.NewMemory()
	g := &rivalStateHeads{Heads: m}
	l, err := memory.New(m, g) // not strict
	if err != nil {
		t.Fatal(err)
	}
	seed(t, l, demo, map[string]string{"a.md": note("a", "A", "alpha")})
	d := newDreamer(t, l, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "x\n"}}}}))
	g.mu.Lock()
	g.store = l
	g.mu.Unlock()
	_, err = d.Run(t.Context(), dreamer.Plan{Scope: demo})
	ps, perr := d.Proposals(t.Context(), demo)
	t.Logf("run err: %v; stored proposals: %d (%v)", err, len(ps), perr)
	// Run documents this: the merging store is detected after the state
	// commit, so the proposal is stored although Run fails.
	if !errors.Is(err, dreamer.ErrInvalidOption) || len(ps) != 1 {
		t.Errorf("run err %v with %d stored proposals; want ErrInvalidOption and the proposal stored", err, len(ps))
	}
}

// TestTwoScopesShareStateWithoutBusy runs concurrent dreams of two
// collections that share the state collection: each ends with exactly one
// open proposal.
func TestTwoScopesShareStateWithoutBusy(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	other := memory.MustParseScope("project/other")
	seed(t, s, demo, map[string]string{"a.md": note("a", "A", "alpha")})
	seed(t, s, other, map[string]string{"a.md": note("a", "A", "alpha")})
	step := dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "x\n"}}}}
	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range 16 {
		wg.Go(func() {
			sc := demo
			if i%2 == 1 {
				sc = other
			}
			d := newDreamer(t, s, dreamertest.New(step), dreamer.WithIDs(func() string { return "p" + string(rune('a'+i)) }))
			_, errs[i] = d.Run(t.Context(), dreamer.Plan{Scope: sc})
		})
	}
	wg.Wait()
	busy, open, ok := 0, 0, 0
	for _, e := range errs {
		switch {
		case e == nil:
			ok++
		case errors.Is(e, dreamer.ErrBusy):
			busy++
		case errors.Is(e, dreamer.ErrDreamOpen):
			open++
		default:
			t.Errorf("unexpected: %v", e)
		}
	}
	t.Logf("ok=%d busy=%d open=%d", ok, busy, open)
	for _, sc := range []memory.Scope{demo, other} {
		d := newDreamer(t, s, dreamertest.New())
		ps, _ := d.Proposals(t.Context(), sc)
		n := 0
		for _, p := range ps {
			if p.Status == dreamer.StatusOpen {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: %d open proposals", sc, n)
		}
	}
}
