package dreamer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
)

type fixedBackend struct{ ops []Op }

func (b fixedBackend) Dream(context.Context, *Input) (*Output, error) {
	return &Output{Report: Report{Ops: b.ops}}, nil
}

// afterSwapHeads runs hook once right after the next successful swap of scope.
type afterSwapHeads struct {
	memory.Heads
	mu    sync.Mutex
	scope string
	hook  func()
}

func (g *afterSwapHeads) Swap(ctx context.Context, scope memory.Scope, old, next string) error {
	err := g.Heads.Swap(ctx, scope, old, next)
	g.mu.Lock()
	h := g.hook
	if err == nil && h != nil && scope.String() == g.scope {
		g.hook = nil
	} else {
		h = nil
	}
	g.mu.Unlock()
	if h != nil {
		h()
	}
	return err
}

func markedNote(name, body string) string {
	return "---\nname: " + name + "\ndescription: d\n---\n" + body + "\n"
}

// TestLateReopenKeepsNewerMerge checks that a stale Accept whose reopen
// arrives late cannot undo the merging mark of a newer Accept: the reopen is
// conditional on the merge attempt that made the mark.
func TestLateReopenKeepsNewerMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	demo := memory.MustParseScope("project/demo")
	m := memory.NewMemory()
	g := &afterSwapHeads{Heads: m, scope: demo.String()}
	s, err := memory.New(m, g, memory.WithRejectStale())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(ctx, demo, "", []memory.Change{
		{Op: memory.OpPut, Path: "a.md", Data: []byte(markedNote("a", "alpha"))},
		{Op: memory.OpPut, Path: "b.md", Data: []byte(markedNote("b", "beta"))},
	}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	be := fixedBackend{ops: []Op{
		{Kind: OpUpdate, Path: "a.md", Content: markedNote("a", "dreamed a")},
		{Kind: OpUpdate, Path: "b.md", Content: markedNote("b", "dreamed b")},
	}}
	dC, _ := New(s, be, WithIDs(func() string { return "p1" }))
	dA, _ := New(s, be) // another process
	p, err := dC.Run(ctx, Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	head, _ := s.Collection(demo).Head(ctx)
	if _, err := s.Commit(ctx, demo, head, []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte(markedNote("a", "edited"))}}, memory.Meta{Session: "agent"}); err != nil {
		t.Fatal(err)
	}
	// A: Accept of all ops marks merging; its merge commit conflicts on a.md;
	// A is slow to run its reopen. Meanwhile the reviewer (C) retries:
	if _, err := dA.update(ctx, demo, func(st *state) (*txn, error) {
		q := st.byID(p.ID)
		q.Status, q.MergeOps, q.mergeToken = StatusMerging, nil, "attempt-a"
		return &txn{reason: "A marks merging"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// C's first Accept finishes A's merge, gets ErrStale, reopens.
	if _, err := dC.Accept(ctx, demo, p.ID, Feedback{}); !errors.Is(err, ErrStale) {
		t.Fatalf("C first accept: %v", err)
	}
	// C accepts only op 1 (b.md). A's late reopen lands right after C's merge commit.
	g.mu.Lock()
	g.hook = func() {
		if err := dA.reopen(ctx, demo, p.ID, "attempt-a"); err != nil {
			t.Errorf("A reopen: %v", err)
		}
	}
	g.mu.Unlock()
	got, err := dC.Accept(ctx, demo, p.ID, Feedback{Ops: []int{1}})
	if err != nil || got.Status != StatusMerged {
		t.Fatalf("C accept(op 1): %+v %v", got, err)
	}
	if b, _ := s.Collection(demo).ReadFile(ctx, "", "b.md"); !strings.Contains(string(b), "dreamed b") {
		t.Fatalf("b.md = %q", b)
	}
	if _, err := dC.Reject(ctx, demo, p.ID, Feedback{Text: "no"}); !errors.Is(err, ErrDecided) {
		t.Fatalf("reject of a merged proposal: %v", err)
	}
}
