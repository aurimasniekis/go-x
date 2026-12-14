package dreamer_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	"github.com/aurimasniekis/go-x/llm/memory"
)

var stateScope = memory.Scope{dreamer.DefaultStateScope}

func oneCreate(tb testing.TB) (*memory.Store, *gateHeads, *dreamer.Dreamer, *dreamer.Proposal) {
	tb.Helper()
	s, g := gatedStore(tb)
	seed(tb, s, demo, map[string]string{"a.md": note("a", "d", "body")})
	step := dreamertest.Step{Report: dreamer.Report{Summary: "s", Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "hello\n"}}}}
	d := newDreamer(tb, s, dreamertest.New(step))
	p, err := d.Run(tb.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		tb.Fatal(err)
	}
	return s, g, d, p
}

// failMerge makes the merge commit of an Accept fail, which leaves the
// proposal merging.
func failMerge(tb testing.TB, g *gateHeads, d *dreamer.Dreamer, p *dreamer.Proposal) {
	tb.Helper()
	g.mu.Lock()
	g.failNext = demo.String()
	g.mu.Unlock()
	if _, err := d.Accept(tb.Context(), demo, p.ID, dreamer.Feedback{Text: "yes"}); !errors.Is(err, errSwap) {
		tb.Fatalf("accept: %v", err)
	}
	got, _ := d.Proposal(tb.Context(), demo, p.ID)
	if got.Status != dreamer.StatusMerging {
		tb.Fatalf("status %s", got.Status)
	}
}

func TestMergingLandedCommitIsMarkedWithoutGuards(t *testing.T) {
	t.Parallel()
	s, g, d, p := oneCreate(t)
	failMerge(t, g, d, p)
	// The merge commit lands by other means (an earlier attempt whose reply
	// was lost), then the head's policy protects what it wrote.
	ch, base, err := d.Changes(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(t.Context(), demo, base, ch, memory.Meta{Key: "dream-" + p.ID, Author: "t"}); err != nil {
		t.Fatal(err)
	}
	head, _ := s.Collection(demo).Head(t.Context())
	if _, err := s.Commit(t.Context(), demo, head, []memory.Change{{Op: memory.OpPut, Path: dreamer.PolicyFile, Data: []byte(`{"protected":["x.md"]}`)}}, memory.Meta{Author: "t", Policy: true}); err != nil {
		t.Fatal(err)
	}
	got, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{})
	if err != nil || got.Status != dreamer.StatusMerged || got.Revision == "" {
		t.Fatalf("accept: %+v %v", got, err)
	}
}

func TestMergingThatFailsGuardsReturnsToOpen(t *testing.T) {
	t.Parallel()
	s, g, d, p := oneCreate(t)
	failMerge(t, g, d, p)
	head, _ := s.Collection(demo).Head(t.Context())
	if _, err := s.Commit(t.Context(), demo, head, []memory.Change{{Op: memory.OpPut, Path: dreamer.PolicyFile, Data: []byte(`{"protected":["x.md"]}`)}}, memory.Meta{Author: "t", Policy: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{}); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Fatalf("accept: %v", err)
	}
	got, _ := d.Proposal(t.Context(), demo, p.ID)
	if got.Status != dreamer.StatusOpen {
		t.Fatalf("status %s", got.Status)
	}
	got, err := d.Reject(t.Context(), demo, p.ID, dreamer.Feedback{Text: "give up"})
	if err != nil || got.Status != dreamer.StatusRejected {
		t.Fatalf("reject: %+v %v", got, err)
	}
	if _, ok := read(t, s, demo, "x.md"); ok {
		t.Fatal("merged")
	}
}

func TestTamperedMergeOpsAreCorrupt(t *testing.T) {
	t.Parallel()
	s, _, d, p := oneCreate(t)
	path := "project+demo/state.json"
	b, err := s.Collection(stateScope).ReadFile(t.Context(), "", path)
	if err != nil {
		t.Fatal(err)
	}
	st := strings.Replace(string(b), `"status":"open"`, `"status":"merging","merge_ops":[5]`, 1)
	head, _ := s.Collection(stateScope).Head(t.Context())
	if _, err := s.Commit(t.Context(), stateScope, head, []memory.Change{{Op: memory.OpPut, Path: path, Data: []byte(st)}}, memory.Meta{Author: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{}); !errors.Is(err, memory.ErrCorrupt) {
		t.Fatalf("accept: %v", err)
	}
	if _, err := d.Reject(t.Context(), demo, p.ID, dreamer.Feedback{}); err != nil {
		t.Fatalf("reject of the tampered proposal: %v", err)
	}
}

func TestFeedbackIsBoundedAndSurvivesTheDecision(t *testing.T) {
	t.Parallel()
	_, _, d, p := oneCreate(t)
	txt := strings.Repeat("\"q\" ", 1000)
	for range 120 {
		if _, err := d.Comment(t.Context(), demo, p.ID, dreamer.Feedback{Text: txt}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := d.Proposal(t.Context(), demo, p.ID)
	size := 0
	for _, f := range got.Feedback {
		size += len(f.Text)
	}
	if len(got.Feedback) > 50 || size > 40<<10 || got.FeedbackDropped < 70 {
		t.Fatalf("feedback not bounded: %d records, %d bytes, %d dropped", len(got.Feedback), size, got.FeedbackDropped)
	}
	seen := map[string]bool{}
	for _, f := range got.Feedback {
		if seen[f.ID] {
			t.Fatalf("duplicate feedback ID %s", f.ID)
		}
		seen[f.ID] = true
	}
	got, err := d.Reject(t.Context(), demo, p.ID, dreamer.Feedback{Text: "no"})
	if err != nil || got.Status != dreamer.StatusRejected {
		t.Fatalf("reject: %+v %v", got, err)
	}
	again, err := d.Proposal(t.Context(), demo, p.ID)
	if err != nil || again.Status != dreamer.StatusRejected || again.Feedback[len(again.Feedback)-1].Text != "no" {
		t.Fatalf("the rejected proposal and its feedback must be kept: %+v %v", again, err)
	}
}
