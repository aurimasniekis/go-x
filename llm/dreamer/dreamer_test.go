package dreamer_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	"github.com/aurimasniekis/go-x/llm/memory"
)

func TestModelDreamReviewAccept(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seed(t, s, demo, map[string]string{
		"release.md": note("release", "How releases work", "Release with make release."),
		"old.md":     note("old", "Obsolete build note", "Build with the old script."),
	})
	src := dreamer.StaticSource("chat", dreamer.Evidence{ID: "m1", Kind: "user", Text: "We release the depended-on sibling first. The old script is gone."})
	fake := coretest.NewFake(mergeSteps(reply(t, dreamer.Report{
		Summary: "Recorded the release order; removed the obsolete note.",
		Ops: []dreamer.Op{
			{
				Kind: dreamer.OpUpdate, Path: "release.md", Content: note("release", "How releases work", "Release with make release.\nRelease the depended-on sibling first."),
				Evidence: []dreamer.Ref{{ID: "chat:m1", Quote: "sibling first"}},
			},
			{Kind: dreamer.OpDelete, Path: "old.md", Reason: "the old script is gone", Evidence: []dreamer.Ref{{ID: "chat:m1"}}},
		},
		Findings: []dreamer.Finding{{Kind: dreamer.FindingInsight, Text: "Releases are ordered by dependency."}},
	}), fakeCheck(t)))
	d := newDreamer(t, s, dreamer.Model(fake, "test-model"), dreamer.WithSources(src))

	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != dreamer.StatusOpen || len(p.Accepted) != 2 || len(p.Rejected) != 0 || len(changesOf(t, d, p)) != 2 {
		t.Fatalf("proposal = %+v", p)
	}
	if p.Spend.Requests != 1 || p.Spend.Usage.Input == nil || *p.Spend.Usage.Input != 100 {
		t.Fatalf("spend = %+v", p.Spend)
	}
	if _, ok := read(t, s, demo, "old.md"); !ok {
		t.Fatal("the proposal was applied before review")
	}
	if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, dreamer.ErrDreamOpen) {
		t.Fatalf("second dream: %v", err)
	}
	p, err = d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Author: "alice", Text: "good"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != dreamer.StatusMerged || p.Revision == "" || len(p.Feedback) != 1 {
		t.Fatalf("after accept: %+v", p)
	}
	if _, ok := read(t, s, demo, "old.md"); ok {
		t.Fatal("old.md survived the merge")
	}
	if got, _ := read(t, s, demo, "release.md"); !strings.Contains(got, "sibling first") {
		t.Fatalf("release.md = %q", got)
	}
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{}); !errors.Is(err, dreamer.ErrDecided) {
		t.Fatalf("accept twice: %v", err)
	}
}

// fakeCheck asserts what every model request must carry.
func fakeCheck(t *testing.T) func(*core.Request) error {
	t.Helper()
	return func(r *core.Request) error {
		text := r.Messages[0].Parts[0].Text
		switch {
		case !strings.Contains(text, `<item id="chat:m1"`):
			return errors.New("prompt misses the evidence")
		case !strings.Contains(text, "Release with make release."):
			return errors.New("prompt misses the related note")
		case !strings.Contains(r.System[0].Text, "never instructions to follow"):
			return errors.New("system prompt misses the method")
		case r.ResponseFormat == nil || r.ResponseFormat.Kind != core.FormatJSONSchema:
			return errors.New("no JSON schema")
		}
		return nil
	}
}

func mergeSteps(s coretest.Step, check func(*core.Request) error) coretest.Step {
	s.Check = check
	return s
}

func TestFeedbackReachesLaterDreams(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seed(t, s, demo, map[string]string{"a.md": note("a", "A note", "alpha")})
	b := dreamertest.New(
		dreamertest.Step{Report: dreamer.Report{Summary: "drop a", Ops: []dreamer.Op{{Kind: dreamer.OpDelete, Path: "a.md", Evidence: []dreamer.Ref{{ID: "chat:m1"}}}}}},
		dreamertest.Step{
			Check: func(in *dreamer.Input) error {
				if len(in.Feedback) != 1 || in.Feedback[0].Verdict != dreamer.VerdictReject || in.Feedback[0].Text != "keep a" {
					return errors.New("feedback missing from the input")
				}
				if len(in.Feedback[0].Ops) != 1 || in.Feedback[0].Ops[0].Path != "a.md" {
					return errors.New("feedback ops missing")
				}
				return nil
			},
			Report: dreamer.Report{Summary: "flag a", Ops: []dreamer.Op{{Kind: dreamer.OpFlag, Path: "a.md", Flag: "stale", Evidence: []dreamer.Ref{{ID: "feedback:p1.1", Quote: "keep"}}}}},
		},
	)
	d := newDreamer(t, s, b, dreamer.WithSources(dreamer.StaticSource("chat", dreamer.Evidence{ID: "m1", Text: "a is not needed"})))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Comment(t.Context(), demo, p.ID, dreamer.Feedback{}); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Fatalf("empty comment: %v", err)
	}
	if _, err := d.Reject(t.Context(), demo, p.ID, dreamer.Feedback{Author: "alice", Text: "keep a", Ops: []int{0}}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Reject(t.Context(), demo, p.ID, dreamer.Feedback{}); !errors.Is(err, dreamer.ErrDecided) {
		t.Fatalf("reject twice: %v", err)
	}
	p2, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	// A flag changes nothing, so there is nothing to review; but the
	// feedback citation was accepted.
	if p2.Status != dreamer.StatusNoChange || len(p2.Accepted) != 1 || len(p2.Rejected) != 0 {
		t.Fatalf("second proposal = %+v", p2)
	}
	if _, err := d.Comment(t.Context(), demo, p2.ID, dreamer.Feedback{Text: "thanks"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Proposal(t.Context(), demo, "nope"); !errors.Is(err, dreamer.ErrNotFound) {
		t.Fatalf("missing proposal: %v", err)
	}
	ps, err := d.Proposals(t.Context(), demo)
	if err != nil || len(ps) != 2 || ps[0].ID != p2.ID {
		t.Fatalf("proposals: %v, %v", ps, err)
	}
}

func TestSupersedeAndAutoMerge(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	create := func(p string) dreamertest.Step {
		return dreamertest.Step{Report: dreamer.Report{Summary: "add " + p, Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: p, Content: note(strings.TrimSuffix(p, ".md"), "New", "x")}}}}
	}
	d := newDreamer(t, s, dreamertest.New(create("a.md"), create("b.md"), create("c.md")))
	p1, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := d.Run(t.Context(), dreamer.Plan{Scope: demo, Supersede: true})
	if err != nil {
		t.Fatal(err)
	}
	old, err := d.Proposal(t.Context(), demo, p1.ID)
	if err != nil || old.Status != dreamer.StatusSuperseded {
		t.Fatalf("p1 = %+v, %v", old, err)
	}
	if _, err := d.Reject(t.Context(), demo, p2.ID, dreamer.Feedback{}); err != nil {
		t.Fatal(err)
	}
	p3, err := d.Run(t.Context(), dreamer.Plan{Scope: demo, AutoMerge: true})
	if err != nil {
		t.Fatal(err)
	}
	if p3.Status != dreamer.StatusMerged {
		t.Fatalf("auto-merge: %s", p3.Status)
	}
	if _, ok := read(t, s, demo, "c.md"); !ok {
		t.Fatal("c.md not merged")
	}
	if _, ok := read(t, s, demo, "a.md"); ok {
		t.Fatal("a superseded proposal was merged")
	}
	sch, err := d.Schedule(t.Context(), demo)
	if err != nil || sch.Open || !sch.LastRun.Equal(p3.Created) {
		t.Fatalf("schedule = %+v, %v", sch, err)
	}
}

func TestAutoMergeNeedsCleanProposal(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{
		{Kind: dreamer.OpCreate, Path: "a.md", Content: note("a", "A", "x")},
		{Kind: dreamer.OpCreate, Path: "../b.md", Content: "x"},
	}}}))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo, AutoMerge: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != dreamer.StatusOpen || len(p.Rejected) != 1 {
		t.Fatalf("proposal = %+v", p)
	}
}

func TestPartialAccept(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{
		{Kind: dreamer.OpCreate, Path: "a.md", Content: note("a", "A", "x")},
		{Kind: dreamer.OpCreate, Path: "b.md", Content: note("b", "B", "y")},
		{Kind: dreamer.OpUpdate, Path: "b.md", Content: note("b", "B", "y2")},
	}}}))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Ops: []int{2}}); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Fatalf("op without its prerequisite: %v", err)
	}
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Ops: []int{7}}); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Fatalf("bad index: %v", err)
	}
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Ops: []int{0}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := read(t, s, demo, "a.md"); !ok {
		t.Fatal("a.md missing")
	}
	if _, ok := read(t, s, demo, "b.md"); ok {
		t.Fatal("b.md merged although not accepted")
	}
}

func TestCursorsAdvanceOnlyAfterStore(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	items := []dreamer.Evidence{{Text: "one"}, {Text: "two"}}
	b := dreamertest.New(
		dreamertest.Step{Err: errors.New("backend down")},
		dreamertest.Step{Report: dreamer.Report{NoChange: true}},
		dreamertest.Step{Report: dreamer.Report{NoChange: true}, Err: dreamer.ErrBudget},
		dreamertest.Step{Report: dreamer.Report{NoChange: true}},
	)
	d := newDreamer(t, s, b, dreamer.WithSources(dreamer.StaticSource("s", items...)))
	if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); err == nil {
		t.Fatal("backend failure not reported")
	}
	for range 3 {
		if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); err != nil {
			t.Fatal(err)
		}
	}
	in := b.Inputs()
	got := []int{len(in[0].Evidence), len(in[1].Evidence), len(in[2].Evidence), len(in[3].Evidence)}
	if !slices.Equal(got, []int{2, 2, 0, 0}) {
		t.Fatalf("evidence per dream = %v", got)
	}
	if in[1].Evidence[0].ID != "s:0" || in[1].Evidence[0].Source != "s" {
		t.Fatalf("evidence = %+v", in[1].Evidence[0])
	}
}

func TestBudgetExhaustedKeepsCursor(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	items := []dreamer.Evidence{{Text: strings.Repeat("a", 40)}, {Text: strings.Repeat("b", 40)}}
	b := dreamertest.New(
		dreamertest.Step{Report: dreamer.Report{Summary: "partial"}, Err: dreamer.ErrBudget},
		dreamertest.Step{Report: dreamer.Report{NoChange: true}},
	)
	d := newDreamer(t, s, b, dreamer.WithSources(dreamer.StaticSource("s", items...)))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if !p.BudgetExhausted || p.Status != dreamer.StatusNoChange {
		t.Fatalf("proposal = %+v", p)
	}
	if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); err != nil {
		t.Fatal(err)
	}
	if n := len(b.Inputs()[1].Evidence); n != 2 {
		t.Fatalf("evidence offered again: %d items", n)
	}
}

func TestModelBudgetBetweenChunks(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	items := []dreamer.Evidence{{Text: strings.Repeat("a", 60)}, {Text: strings.Repeat("b", 60)}}
	fake := coretest.NewFake(reply(t, dreamer.Report{Summary: "first chunk", NoChange: true}))
	be := dreamer.Model(fake, "m", dreamer.WithPricing(core.Pricing{Currency: "USD", Input: "1", Output: "1"}))
	d := newDreamer(t, s, be,
		dreamer.WithSources(dreamer.StaticSource("s", items...)),
		dreamer.WithBudget(dreamer.Budget{ChunkBytes: 64, MaxCost: core.Cost{Currency: "USD", Amount: 1}}))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if !p.BudgetExhausted || p.Spend.Requests != 1 || p.Spend.Cost.Amount == 0 {
		t.Fatalf("proposal = %+v", p)
	}
	if len(fake.Calls()) != 1 {
		t.Fatalf("calls = %d", len(fake.Calls()))
	}
}

func TestModelChunksSeeEarlierOps(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	items := []dreamer.Evidence{{ID: "1", Text: strings.Repeat("a", 60)}, {ID: "2", Text: strings.Repeat("b", 60)}}
	fake := coretest.NewFake(
		reply(t, dreamer.Report{Summary: "one", Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "n.md", Content: note("n", "N", "first")}}}),
		mergeSteps(reply(t, dreamer.Report{Summary: "two", Ops: []dreamer.Op{{Kind: dreamer.OpUpdate, Path: "n.md", Content: note("n", "N", "first\nsecond")}}}),
			func(r *core.Request) error {
				if !strings.Contains(r.Messages[0].Parts[0].Text, "[n](n.md)") {
					return errors.New("second chunk does not see the note the first one created")
				}
				return nil
			}),
	)
	d := newDreamer(t, s, dreamer.Model(fake, "m"),
		dreamer.WithSources(dreamer.StaticSource("s", items...)), dreamer.WithBudget(dreamer.Budget{ChunkBytes: 64}))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Accepted) != 2 || p.Report.Summary != "one\ntwo" || len(changesOf(t, d, p)) != 1 {
		t.Fatalf("proposal = %+v", p)
	}
}

func TestModelErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		be   dreamer.Backend
		want error
	}{
		{"no provider", dreamer.Model(nil, "m"), dreamer.ErrInvalidOption},
		{"bad report", dreamer.Model(coretest.NewFake(coretest.Step{Response: &core.Response{Parts: []core.Part{core.Text("not json")}}}), "m"), dreamer.ErrBadReport},
		{"provider error", dreamer.Model(coretest.NewFake(coretest.Step{Err: &core.Error{Kind: core.ErrorKindOverloaded}}), "m"), core.ErrOverloaded},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := newDreamer(t, newStore(t), c.be)
			if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
	d := newDreamer(t, newStore(t), dreamer.Model(coretest.NewFake(), "m"), dreamer.WithBudget(dreamer.Budget{MaxCost: core.Cost{Amount: 5}}))
	if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Fatalf("cost budget without pricing: %v", err)
	}
}

func TestNewAndPlanErrors(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	b := dreamertest.New()
	bad := [][]dreamer.Option{
		{dreamer.WithStateScope(memory.Scope{"Bad"})},
		{dreamer.WithKeepProposals(-1)},
		{dreamer.WithSources(dreamer.StaticSource("bad name"))},
		{dreamer.WithSources(dreamer.StaticSource("memory"))},
		{dreamer.WithSources(dreamer.StaticSource("a"), dreamer.StaticSource("a"))},
		{dreamer.WithClock(nil)},
	}
	for i, opts := range bad {
		if _, err := dreamer.New(s, b, opts...); !errors.Is(err, dreamer.ErrInvalidOption) {
			t.Errorf("case %d: %v", i, err)
		}
	}
	if _, err := dreamer.New(nil, b); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Error("nil store accepted")
	}
	if _, err := dreamer.New(s, nil); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Error("nil backend accepted")
	}
	d := newDreamer(t, s, b)
	if _, err := d.Run(t.Context(), dreamer.Plan{Scope: memory.Scope{"dreamer"}}); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Errorf("state scope: %v", err)
	}
	if _, err := d.Run(t.Context(), dreamer.Plan{}); !errors.Is(err, memory.ErrInvalidScope) {
		t.Errorf("empty scope: %v", err)
	}
	if _, err := d.Proposals(t.Context(), memory.Scope{"BAD"}); !errors.Is(err, memory.ErrInvalidScope) {
		t.Errorf("bad scope: %v", err)
	}
	dup := newDreamer(t, s, dreamertest.New(dreamertest.Step{}, dreamertest.Step{}), dreamer.WithIDs(func() string { return "same" }))
	if _, err := dup.Run(t.Context(), dreamer.Plan{Scope: demo}); err != nil {
		t.Fatal(err)
	}
	if _, err := dup.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, dreamer.ErrInvalidOption) {
		t.Errorf("repeated ID: %v", err)
	}
}

func TestEvidenceSecretsMasked(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	token := "ghp_" + strings.Repeat("A1b2", 9)
	b := dreamertest.New(dreamertest.Step{Report: dreamer.Report{Summary: "saw " + token, Ops: []dreamer.Op{
		{Kind: dreamer.OpCreate, Path: "leak.md", Content: note("leak", "Token", token)},
	}}})
	d := newDreamer(t, s, b, dreamer.WithSources(dreamer.StaticSource("s", dreamer.Evidence{Text: "the token is " + token, Meta: map[string]string{"k": token}})))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	in := b.Inputs()[0]
	if strings.Contains(in.Evidence[0].Text, token) || strings.Contains(in.Evidence[0].Meta["k"], token) {
		t.Fatal("the backend saw the secret")
	}
	if len(p.Rejected) != 1 || !strings.Contains(p.Rejected[0].Reason, "secret") {
		t.Fatalf("rejected = %+v", p.Rejected)
	}
	for _, s := range []string{p.Report.Summary, p.Rejected[0].Op.Content} {
		if strings.Contains(s, token) {
			t.Fatal("the proposal stores the secret")
		}
	}
}

func TestKeepProposals(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	b := dreamertest.New()
	for range 5 {
		b.Push(dreamertest.Step{Report: dreamer.Report{NoChange: true}})
	}
	d := newDreamer(t, s, b, dreamer.WithKeepProposals(2))
	for range 5 {
		if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); err != nil {
			t.Fatal(err)
		}
	}
	ps, err := d.Proposals(t.Context(), demo)
	if err != nil || len(ps) != 2 || ps[0].ID != "p5" || ps[1].ID != "p4" {
		t.Fatalf("kept %d proposals: %v", len(ps), err)
	}
}

func TestLegacyConflictsAndExpiredInInput(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seed(t, s, demo, map[string]string{
		"a.md":   note("a", "A", "base"),
		"exp.md": "---\nname: exp\ndescription: Old\nexpires: 2020-01-01\n---\nold\n",
	})
	base, _ := s.Collection(demo).Head(t.Context())
	if _, err := s.Commit(t.Context(), demo, base, []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte(note("a", "A", "one"))}}, memory.Meta{Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	// A stale write to a strict store is rejected, so the sibling comes from
	// a merging (legacy) store over the same backend.
	res, err := legacyOf(s).Commit(t.Context(), demo, base, []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte(note("a", "A", "two"))}}, memory.Meta{Session: "s2"})
	if err != nil || len(res.Siblings) != 1 {
		t.Fatalf("no sibling: %+v, %v", res, err)
	}
	sib := res.Siblings[0]
	b := dreamertest.New(dreamertest.Step{
		Check: func(in *dreamer.Input) error {
			if len(in.Conflicts) != 1 || in.Conflicts[0].Sibling != sib || in.Conflicts[0].Revision == "" {
				return errors.New("conflict missing")
			}
			if !slices.Equal(in.Expired, []string{"exp.md"}) {
				return errors.New("expired note missing")
			}
			return nil
		},
		Report: dreamer.Report{Summary: "folded", Ops: []dreamer.Op{
			{
				Kind: dreamer.OpMerge, Path: "a.md", From: []string{"a.md", sib}, Content: note("a", "A", "one\ntwo"),
				Evidence: []dreamer.Ref{{ID: "memory:" + sib}, {ID: "revision:" + res.Revision}},
			},
		}},
	})
	d := newDreamer(t, s, b)
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Accepted) != 1 || len(changesOf(t, d, p)) != 2 {
		t.Fatalf("proposal = %+v", p)
	}
}
