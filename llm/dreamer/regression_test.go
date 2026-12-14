package dreamer_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// gateHeads wraps a Heads backend. Armed with n, the next n swaps of the
// state collection wait for each other, so that n writers that loaded the
// same state commit from it concurrently. failNext makes the next swap of
// another scope fail.
type gateHeads struct {
	memory.Heads
	mu       sync.Mutex
	armed    int
	wg       *sync.WaitGroup
	failNext string
}

var errSwap = errors.New("swap failed")

// conflictHeads wraps a Heads backend. Armed with rival, a swap of the
// state collection is first preceded by a commit of another writer to the
// state file (every swap, or only the first one), so that the swapping
// commit is stale.
type conflictHeads struct {
	memory.Heads
	mu    sync.Mutex
	store *memory.Store
	every bool
	n     int
	busy  bool
	// cancel, when set, is called by the first rival commit.
	cancel context.CancelFunc
}

func (g *conflictHeads) rival(s *memory.Store, every bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.store, g.every = s, every
}

func (g *conflictHeads) commits() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.n
}

func (g *conflictHeads) Swap(ctx context.Context, scope memory.Scope, old, next string) error {
	g.mu.Lock()
	hit := g.store != nil && !g.busy && scope.String() == dreamer.DefaultStateScope && (g.every || g.n == 0)
	if hit {
		g.busy = true
		g.n++
	}
	n, s := g.n, g.store
	g.mu.Unlock()
	if hit {
		state := memory.Scope{dreamer.DefaultStateScope}
		head, err := s.Collection(state).Head(ctx)
		if err == nil {
			_, err = s.Commit(ctx, state, head, []memory.Change{{Op: memory.OpPut, Path: "project+demo/state.json", Data: []byte(`{"write":"rival` + strconv.Itoa(n) + `"}`)}}, memory.Meta{Author: "rival"})
		}
		g.mu.Lock()
		g.busy = false
		cancel := g.cancel
		g.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if err != nil {
			return err
		}
	}
	return g.Heads.Swap(ctx, scope, old, next)
}

func (g *gateHeads) arm(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.wg = &sync.WaitGroup{}
	g.wg.Add(n)
	g.armed = n
}

func (g *gateHeads) Swap(ctx context.Context, scope memory.Scope, old, next string) error {
	g.mu.Lock()
	var wg *sync.WaitGroup
	if scope.String() == dreamer.DefaultStateScope && g.armed > 0 {
		g.armed--
		wg = g.wg
	}
	fail := g.failNext != "" && scope.String() == g.failNext
	if fail {
		g.failNext = ""
	}
	g.mu.Unlock()
	if wg != nil {
		wg.Done()
		wg.Wait()
	}
	if fail {
		return errSwap
	}
	return g.Heads.Swap(ctx, scope, old, next)
}

func gatedStore(tb testing.TB, opts ...memory.Option) (*memory.Store, *gateHeads) {
	tb.Helper()
	m := memory.NewMemory()
	g := &gateHeads{Heads: m}
	s, err := memory.New(m, g, append([]memory.Option{memory.WithRejectStale()}, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	return s, g
}

// stateFiles lists the state collection's files.
func stateFiles(tb testing.TB, s *memory.Store) []string {
	tb.Helper()
	snap, err := s.Collection(memory.Scope{dreamer.DefaultStateScope}).Snapshot(tb.Context(), "")
	if err != nil {
		tb.Fatal(err)
	}
	var out []string
	for _, f := range snap.Files {
		out = append(out, f.Path)
	}
	return out
}

// checkNoLeftovers fails when a lost state commit left a conflict sibling
// or a body that the state does not list.
func checkNoLeftovers(tb testing.TB, s *memory.Store, d *dreamer.Dreamer, scope memory.Scope) {
	tb.Helper()
	ps, err := d.Proposals(tb.Context(), scope)
	if err != nil {
		tb.Fatal(err)
	}
	listed := map[string]bool{}
	for _, p := range ps {
		listed[strings.Join(scope, "+")+"/proposals/"+p.ID+".json"] = true
	}
	for _, f := range stateFiles(tb, s) {
		if strings.Contains(f, "~") || (strings.Contains(f, "/proposals/") && !listed[f]) {
			tb.Errorf("leftover state file %s (all: %v)", f, stateFiles(tb, s))
		}
	}
}

// TestTwoDreamersOneOpen races two Dreamers on one store: both read the
// same state and commit their proposal from it. Only one may be stored.
func TestTwoDreamersOneOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ops  []dreamer.Op
		want error
	}{
		{"open proposals", []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "hello\n"}}, dreamer.ErrDreamOpen},
		{"no-change dreams", nil, dreamer.ErrBusy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, g := gatedStore(t)
			seed(t, s, demo, map[string]string{"a.md": note("a", "d", "body")})
			step := dreamertest.Step{Report: dreamer.Report{Summary: "s", Ops: tc.ops}}
			src := dreamer.StaticSource("chat", dreamer.Evidence{Text: "x"})
			d1 := newDreamer(t, s, dreamertest.New(step), dreamer.WithIDs(func() string { return "d1" }), dreamer.WithSources(src))
			d2 := newDreamer(t, s, dreamertest.New(step), dreamer.WithIDs(func() string { return "d2" }), dreamer.WithSources(src))
			g.arm(2)
			errs := make([]error, 2)
			var wg sync.WaitGroup
			for i, d := range []*dreamer.Dreamer{d1, d2} {
				wg.Go(func() { _, errs[i] = d.Run(t.Context(), dreamer.Plan{Scope: demo}) })
			}
			wg.Wait()
			if (errs[0] == nil) == (errs[1] == nil) {
				t.Fatalf("want exactly one stored dream: %v, %v", errs[0], errs[1])
			}
			lost := errs[0]
			if lost == nil {
				lost = errs[1]
			}
			if !errors.Is(lost, tc.want) {
				t.Fatalf("loser: %v, want %v", lost, tc.want)
			}
			ps, err := d1.Proposals(t.Context(), demo)
			if err != nil || len(ps) != 1 {
				t.Fatalf("proposals %d, %v", len(ps), err)
			}
			checkNoLeftovers(t, s, d1, demo)
			// The winner's cursors were stored: the next dream sees no
			// evidence.
			d3 := newDreamer(t, s, dreamertest.New(dreamertest.Step{Check: func(in *dreamer.Input) error {
				if len(in.Evidence) != 0 {
					return errors.New("evidence read again")
				}
				return nil
			}}), dreamer.WithIDs(func() string { return "d3" }), dreamer.WithSources(src))
			if _, err := d3.Run(t.Context(), dreamer.Plan{Scope: demo, Supersede: true}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestAcceptRejectRace races Accept and Reject of one proposal on two
// Dreamers: exactly one decides it, and the collection matches.
func TestAcceptRejectRace(t *testing.T) {
	t.Parallel()
	for i := range 6 {
		s, g := gatedStore(t)
		seed(t, s, demo, map[string]string{"a.md": note("a", "d", "body")})
		step := dreamertest.Step{Report: dreamer.Report{Summary: "s", Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "hello\n"}}}}
		d1 := newDreamer(t, s, dreamertest.New(step))
		d2 := newDreamer(t, s, dreamertest.New())
		p, err := d1.Run(t.Context(), dreamer.Plan{Scope: demo})
		if err != nil {
			t.Fatal(err)
		}
		g.arm(2)
		var aerr, rerr error
		var wg sync.WaitGroup
		wg.Go(func() { _, aerr = d1.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Text: "yes"}) })
		wg.Go(func() { _, rerr = d2.Reject(t.Context(), demo, p.ID, dreamer.Feedback{Text: "no"}) })
		wg.Wait()
		if (aerr == nil) == (rerr == nil) {
			t.Fatalf("round %d: want exactly one decision: accept %v, reject %v", i, aerr, rerr)
		}
		got, err := d2.Proposal(t.Context(), demo, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, merged := read(t, s, demo, "x.md")
		switch {
		case aerr == nil && (got.Status != dreamer.StatusMerged || !merged || !errors.Is(rerr, dreamer.ErrDecided)):
			t.Fatalf("round %d: accept won, but status %s, merged %v, reject %v", i, got.Status, merged, rerr)
		case rerr == nil && (got.Status != dreamer.StatusRejected || merged || !errors.Is(aerr, dreamer.ErrDecided)):
			t.Fatalf("round %d: reject won, but status %s, merged %v, accept %v", i, got.Status, merged, aerr)
		}
		if len(got.Feedback) != 1 {
			t.Fatalf("round %d: feedback %+v", i, got.Feedback)
		}
		checkNoLeftovers(t, s, d1, demo)
	}
}

func TestAcceptFinishesMerging(t *testing.T) {
	t.Parallel()
	s, g := gatedStore(t)
	seed(t, s, demo, map[string]string{"a.md": note("a", "d", "body")})
	step := dreamertest.Step{Report: dreamer.Report{Summary: "s", Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "hello\n"}}}}
	d := newDreamer(t, s, dreamertest.New(step))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.failNext = demo.String()
	g.mu.Unlock()
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Text: "yes"}); !errors.Is(err, errSwap) {
		t.Fatalf("accept: %v", err)
	}
	got, _ := d.Proposal(t.Context(), demo, p.ID)
	if got.Status != dreamer.StatusMerging {
		t.Fatalf("status %s", got.Status)
	}
	if _, err := d.Reject(t.Context(), demo, p.ID, dreamer.Feedback{}); !errors.Is(err, dreamer.ErrDecided) {
		t.Fatalf("reject while merging: %v", err)
	}
	got, err = d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Text: "again"})
	if err != nil || got.Status != dreamer.StatusMerged || len(got.Feedback) != 1 {
		t.Fatalf("finish: %+v %v", got, err)
	}
	if _, ok := read(t, s, demo, "x.md"); !ok {
		t.Fatal("not merged")
	}
}

func bodyOf(tb testing.TB, s *memory.Store, id string) string {
	tb.Helper()
	b, err := s.Collection(memory.Scope{dreamer.DefaultStateScope}).ReadFile(tb.Context(), "", "project+demo/proposals/"+id+".json")
	if err != nil {
		tb.Fatal(err)
	}
	return string(b)
}

func TestProposalSize(t *testing.T) {
	t.Parallel()
	t.Run("many rejected ops", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		seed(t, s, demo, map[string]string{"a.md": note("a", "d", "body")})
		body := strings.Repeat("plain text line\n", 30<<10/16)
		var ops []dreamer.Op
		for i := range 160 {
			ops = append(ops, dreamer.Op{Kind: dreamer.OpCreate, Path: "n" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".txt", Content: body})
		}
		d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: ops}}))
		p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Rejected) != 100 || p.RejectedOmitted != 60 || p.Rejected[0].ContentBytes != len(body) || len(p.Rejected[0].Op.Content) > dreamer.DefaultExcerptBytes {
			t.Fatalf("rejected %d (+%d), first %d bytes of %d", len(p.Rejected), p.RejectedOmitted, len(p.Rejected[0].Op.Content), p.Rejected[0].ContentBytes)
		}
		if n := len(bodyOf(t, s, p.ID)); n > 256<<10 {
			t.Fatalf("stored proposal is %d bytes", n)
		}
	})
	t.Run("html content stored once, unescaped", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		seed(t, s, demo, map[string]string{"a.md": note("a", "d", "body")})
		body := strings.Repeat("<a>&</a>\n", 60<<10/9)
		var ops []dreamer.Op
		for _, n := range []string{"a", "b", "c", "d"} {
			ops = append(ops, dreamer.Op{Kind: dreamer.OpCreate, Path: n + ".txt", Content: body})
		}
		d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: ops}}),
			dreamer.WithGuards(dreamer.Guards{MaxChangedBytes: -1}))
		p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
		if err != nil {
			t.Fatal(err)
		}
		stored := bodyOf(t, s, p.ID)
		escaped := string([]byte{'\\', 'u', '0', '0', '3', 'c'})
		if len(p.Accepted) != 4 || strings.Contains(stored, escaped) || len(stored) > 5*len(body) {
			t.Fatalf("accepted %d, stored %d bytes for %d of content", len(p.Accepted), len(stored), 4*len(body))
		}
	})
	t.Run("too large for the store", func(t *testing.T) {
		t.Parallel()
		m := memory.NewMemory()
		s, err := memory.New(m, m, memory.WithRejectStale(), memory.WithLimits(memory.Limits{NoteBytes: 40 << 10}))
		if err != nil {
			t.Fatal(err)
		}
		seed(t, s, demo, map[string]string{"a.md": note("a", "d", "body")})
		body := strings.Repeat("x", 20<<10) + "\n"
		ops := []dreamer.Op{
			{Kind: dreamer.OpCreate, Path: "b.txt", Content: body},
			{Kind: dreamer.OpCreate, Path: "c.txt", Content: body},
			{Kind: dreamer.OpCreate, Path: "d.txt", Content: body},
		}
		src := dreamer.StaticSource("chat", dreamer.Evidence{Text: "costly"})
		b := dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: ops}}, dreamertest.Step{Check: func(in *dreamer.Input) error {
			if len(in.Evidence) != 0 {
				return errors.New("the same evidence was read again")
			}
			return nil
		}})
		d := newDreamer(t, s, b, dreamer.WithSources(src))
		p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
		if err != nil {
			t.Fatal(err)
		}
		if p.Status != dreamer.StatusNoChange || len(p.Accepted) != 0 || !strings.Contains(strings.Join(p.Notes, ";"), "too large") {
			t.Fatalf("status %s, accepted %d, notes %v", p.Status, len(p.Accepted), p.Notes)
		}
		if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("option", func(t *testing.T) {
		t.Parallel()
		if _, err := dreamer.New(newStore(t), dreamertest.New(), dreamer.WithMaxProposalBytes(100)); !errors.Is(err, dreamer.ErrInvalidOption) {
			t.Fatalf("tiny limit: %v", err)
		}
		s := newStore(t)
		body := strings.Repeat("y", 30<<10) + "\n"
		d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "b.txt", Content: body}}}}),
			dreamer.WithMaxProposalBytes(24<<10))
		p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
		if err != nil || len(p.Accepted) != 0 || p.Rejected[0].ContentBytes != len(body) {
			t.Fatalf("proposal %+v, %v", p, err)
		}
	})
}

// TestWorkspaceHiddenFiles checks that a workspace dream reports no
// phantom changes for the policy file or a stored index, so AutoMerge works,
// and that real changes to them are rejected.
func TestWorkspaceHiddenFiles(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, opts ...memory.Option) *memory.Store {
		t.Helper()
		m := memory.NewMemory()
		s, err := memory.New(m, m, append([]memory.Option{memory.WithRejectStale()}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		head, _ := s.Collection(demo).Head(t.Context())
		if _, err := s.Commit(t.Context(), demo, head, []memory.Change{
			{Op: memory.OpPut, Path: "a.md", Data: []byte(note("a", "d", "body"))},
			{Op: memory.OpPut, Path: dreamer.PolicyFile, Data: []byte(`{"protected":["keep/"]}`)},
		}, memory.Meta{Author: "t", Policy: true}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	create := dreamer.Report{Summary: "x", Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "b.md"}}}
	for _, tc := range []struct {
		name string
		opts []memory.Option
	}{{"policy", nil}, {"policy and stored index", []memory.Option{memory.WithStoredIndex(memory.RenderOptions{})}}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := setup(t, tc.opts...)
			b := dreamertest.NewWorkspace(dreamertest.Step{Write: map[string]string{"b.md": note("b", "d", "new")}, Report: create})
			d := newDreamer(t, s, b, dreamer.WithWorkDir(t.TempDir()))
			p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo, AutoMerge: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Rejected) != 0 || p.Status != dreamer.StatusMerged {
				t.Fatalf("status %s, rejected %+v", p.Status, p.Rejected)
			}
		})
	}
	t.Run("changed policy", func(t *testing.T) {
		t.Parallel()
		s := setup(t)
		b := dreamertest.NewWorkspace(dreamertest.Step{
			Check: func(in *dreamer.Input) error {
				pol := filepath.Join(in.Dir, dreamer.MemoryDir, filepath.FromSlash(dreamer.PolicyFile))
				return os.WriteFile(pol, []byte("{}"), 0o600)
			},
			Write: map[string]string{"b.md": note("b", "d", "new")}, Report: create,
		})
		d := newDreamer(t, s, b, dreamer.WithWorkDir(t.TempDir()))
		p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo, AutoMerge: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Rejected) != 1 || p.Rejected[0].Op.Path != dreamer.PolicyFile || p.Status != dreamer.StatusOpen || len(p.Accepted) != 1 {
			t.Fatalf("status %s, rejected %+v", p.Status, p.Rejected)
		}
	})
}

// TestAcceptRechecksGuards edits a stored proposal so that it changes a
// pinned note, and accepts only an op whose link target another op creates.
func TestAcceptRechecksGuards(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seed(t, s, demo, map[string]string{
		"a.md":   note("a", "A", "alpha"),
		"pin.md": "---\nname: pin\ndescription: Pinned\npinned: true\n---\nrule\n",
	})
	d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{
		{Kind: dreamer.OpCreate, Path: "b.md", Content: note("b", "B", "beta")},
		{Kind: dreamer.OpUpdate, Path: "a.md", Content: note("a", "A", "alpha\nsee [[b]]")},
	}}}))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil || len(p.Accepted) != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Ops: []int{1}}); !errors.Is(err, dreamer.ErrInvalidOption) || !strings.Contains(err.Error(), "index problem") {
		t.Fatalf("partial accept with a dangling link: %v", err)
	}
	state := memory.Scope{dreamer.DefaultStateScope}
	path := "project+demo/proposals/" + p.ID + ".json"
	tampered := strings.ReplaceAll(bodyOf(t, s, p.ID), `"path":"b.md"`, `"path":"pin.md"`)
	tampered = strings.ReplaceAll(tampered, `"kind":"create"`, `"kind":"update"`)
	head, _ := s.Collection(state).Head(t.Context())
	if _, err := s.Commit(t.Context(), state, head, []memory.Change{{Op: memory.OpPut, Path: path, Data: []byte(tampered)}}, memory.Meta{Author: "agent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{}); !errors.Is(err, dreamer.ErrInvalidOption) || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("tampered accept: %v", err)
	}
	if got, _ := read(t, s, demo, "pin.md"); !strings.Contains(got, "rule") {
		t.Fatalf("pinned note changed: %q", got)
	}
}

// TestAcceptStale checks the merge of an accepted proposal like a git push:
// a note changed since the proposal's base makes Accept fail with ErrStale
// and hands the proposal back to review, while a change to another note
// does not matter.
func TestAcceptStale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, edited string
		stale        bool
	}{
		{"same note", "a.md", true},
		{"other note", "b.md", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			seed(t, s, demo, map[string]string{"a.md": note("a", "A", "alpha"), "b.md": note("b", "B", "beta")})
			d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{
				{Kind: dreamer.OpUpdate, Path: "a.md", Content: note("a", "A", "dreamed")},
			}}}))
			p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
			if err != nil {
				t.Fatal(err)
			}
			head, _ := s.Collection(demo).Head(t.Context())
			edit := []memory.Change{{Op: memory.OpPut, Path: tc.edited, Data: []byte(note(strings.TrimSuffix(tc.edited, ".md"), "X", "edited"))}}
			if _, err := s.Commit(t.Context(), demo, head, edit, memory.Meta{Session: "agent"}); err != nil {
				t.Fatal(err)
			}
			got, err := d.Accept(t.Context(), demo, p.ID, dreamer.Feedback{Text: "yes"})
			if !tc.stale {
				if err != nil || got.Status != dreamer.StatusMerged || len(got.Siblings) != 0 {
					t.Fatalf("%+v %v", got, err)
				}
				if a, _ := read(t, s, demo, "a.md"); !strings.Contains(a, "dreamed") {
					t.Fatalf("a.md = %q", a)
				}
				return
			}
			if !errors.Is(err, dreamer.ErrStale) || !errors.Is(err, memory.ErrConflict) {
				t.Fatalf("accept: %v", err)
			}
			if a, _ := read(t, s, demo, "a.md"); strings.Contains(a, "dreamed") || !strings.Contains(a, "edited") {
				t.Fatalf("a.md = %q", a)
			}
			if got, err = d.Proposal(t.Context(), demo, p.ID); err != nil || got.Status != dreamer.StatusOpen {
				t.Fatalf("%+v %v", got, err)
			}
			if _, err := d.Reject(t.Context(), demo, p.ID, dreamer.Feedback{Text: "stale"}); err != nil {
				t.Fatalf("reject: %v", err)
			}
		})
	}
}

// TestStateRetriesBounded checks that a state change that keeps losing
// fails with ErrBusy instead of looping.
func TestStateRetriesBounded(t *testing.T) {
	t.Parallel()
	m := memory.NewMemory()
	g := &conflictHeads{Heads: m}
	s, err := memory.New(m, g, memory.WithRejectStale())
	if err != nil {
		t.Fatal(err)
	}
	seed(t, s, demo, map[string]string{"a.md": note("a", "A", "alpha")})
	d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "x\n"}}}}))
	g.rival(s, true)
	if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, dreamer.ErrBusy) || !errors.Is(err, memory.ErrBusy) {
		t.Fatalf("run: %v", err)
	}
	if n := g.commits(); n < 2 {
		t.Fatalf("retried %d times", n)
	}
}

// TestStateRetryStopsOnCancel checks that the wait before a retry ends
// with the context.
func TestStateRetryStopsOnCancel(t *testing.T) {
	t.Parallel()
	m := memory.NewMemory()
	g := &conflictHeads{Heads: m}
	s, err := memory.New(m, g, memory.WithRejectStale())
	if err != nil {
		t.Fatal(err)
	}
	seed(t, s, demo, map[string]string{"a.md": note("a", "A", "alpha")})
	d := newDreamer(t, s, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "x\n"}}}}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g.cancel = cancel
	g.rival(s, true)
	if _, err := d.Run(ctx, dreamer.Plan{Scope: demo}); !errors.Is(err, context.Canceled) {
		t.Fatalf("run: %v", err)
	}
}

// TestMergingStoreRejected checks that a store that merges state commits is
// reported.
func TestMergingStoreRejected(t *testing.T) {
	t.Parallel()
	// Another writer changes the state between this dream's read and its commit.
	m := memory.NewMemory()
	g := &conflictHeads{Heads: m}
	l, err := memory.New(m, g)
	if err != nil {
		t.Fatal(err)
	}
	d := newDreamer(t, l, dreamertest.New(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "x.md", Content: "x\n"}}}}))
	seed(t, l, demo, map[string]string{"a.md": note("a", "A", "alpha")})
	g.rival(l, false)
	if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, dreamer.ErrInvalidOption) || !strings.Contains(err.Error(), "WithRejectStale") {
		t.Fatalf("run: %v", err)
	}
}

func TestHeadlessMaxTurns(t *testing.T) {
	t.Parallel()
	client, _ := fakeHeadless(t, headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(headlesstest.SessionID), headlesstest.ErrorResult("error_max_turns", "turns")), headlesstest.WaitEOF())
	d := newDreamer(t, newStore(t), dreamer.Headless(client), dreamer.WithWorkDir(t.TempDir()))
	p, err := d.Run(t.Context(), dreamer.Plan{Scope: demo})
	if err != nil || !p.BudgetExhausted {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestDotProposalID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{".", ".."} {
		d := newDreamer(t, newStore(t), dreamertest.New(), dreamer.WithIDs(func() string { return id }))
		if _, err := d.Run(t.Context(), dreamer.Plan{Scope: demo}); !errors.Is(err, dreamer.ErrInvalidOption) {
			t.Fatalf("id %q: %v", id, err)
		}
	}
}
