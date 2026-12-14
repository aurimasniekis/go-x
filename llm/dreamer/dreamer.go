package dreamer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/redact"
)

// Default budget values. See [Budget].
const (
	DefaultMaxEvidenceBytes = 256 << 10
	DefaultChunkBytes       = 64 << 10
	DefaultNoteBytes        = 64 << 10
	DefaultMaxTurns         = 30
	DefaultMaxOutputTokens  = 8192
	DefaultRawBytes         = 64 << 10
	DefaultExcerptBytes     = 300
	// DefaultKeepProposals is how many proposals per collection are kept
	// in the state collection; older decided ones are deleted.
	DefaultKeepProposals = 100
	// DefaultFeedbackLimit is how many feedback records a dream sees.
	DefaultFeedbackLimit = 20
)

// DefaultStateScope is the collection the dreamer keeps its proposals,
// feedback and evidence cursors in (see [WithStateScope]).
const DefaultStateScope = "dreamer"

// Budget bounds a dream. A zero field means its default.
type Budget struct {
	// MaxEvidenceBytes caps the evidence text one dream reads from all
	// sources together (default [DefaultMaxEvidenceBytes]).
	MaxEvidenceBytes int64
	// ChunkBytes is the evidence per model request (default
	// [DefaultChunkBytes]); the Model backend makes one request per chunk.
	ChunkBytes int64
	// NoteBytes is the full note text per model request (default
	// [DefaultNoteBytes]); the other notes appear in the index only.
	NoteBytes int64
	// MaxCost, when its Amount is positive, ends the dream once it has
	// cost that much: between chunks in model mode (which needs
	// [WithPricing]), through the CLI's budget in workspace mode (which
	// needs currency "USD" or none).
	MaxCost core.Cost
	// MaxTurns caps the agent turns in workspace mode (default
	// [DefaultMaxTurns]).
	MaxTurns int
	// MaxOutputTokens caps each model reply (default
	// [DefaultMaxOutputTokens]).
	MaxOutputTokens int
	// RawBytes caps the raw backend output kept with a proposal (default
	// [DefaultRawBytes]).
	RawBytes int
	// ExcerptBytes caps each evidence item's text kept with a proposal
	// (default [DefaultExcerptBytes]).
	ExcerptBytes int
}

func (b Budget) withDefaults() Budget {
	if b.MaxEvidenceBytes <= 0 {
		b.MaxEvidenceBytes = DefaultMaxEvidenceBytes
	}
	if b.ChunkBytes <= 0 {
		b.ChunkBytes = DefaultChunkBytes
	}
	if b.NoteBytes <= 0 {
		b.NoteBytes = DefaultNoteBytes
	}
	if b.MaxTurns <= 0 {
		b.MaxTurns = DefaultMaxTurns
	}
	if b.MaxOutputTokens <= 0 {
		b.MaxOutputTokens = DefaultMaxOutputTokens
	}
	if b.RawBytes <= 0 {
		b.RawBytes = DefaultRawBytes
	}
	if b.ExcerptBytes <= 0 {
		b.ExcerptBytes = DefaultExcerptBytes
	}
	return b
}

// Option configures [New].
type Option func(*Dreamer)

// WithSources sets the evidence sources, read in order until the evidence
// budget is used up.
func WithSources(s ...Source) Option { return func(d *Dreamer) { d.sources = slices.Clone(s) } }

// WithBudget sets the budget.
func WithBudget(b Budget) Option { return func(d *Dreamer) { d.budget = b } }

// WithGuards sets the guardrails (default: the zero [Guards], which means
// every default).
func WithGuards(g Guards) Option { return func(d *Dreamer) { d.guards = g } }

// WithInstructions adds host instructions to the fixed [Method].
func WithInstructions(s string) Option { return func(d *Dreamer) { d.instructions = s } }

// WithReviewer sets a [Reviewer] for destructive ops.
func WithReviewer(r Reviewer) Option { return func(d *Dreamer) { d.reviewer = r } }

// WithClock sets the source of the current time (default time.Now).
func WithClock(now func() time.Time) Option { return func(d *Dreamer) { d.now = now } }

// WithIDs sets the proposal ID generator. IDs must be 1 to 64 letters,
// digits, '.', '_' or '-', and unique. The default is the UTC time and 8
// random hex digits, such as "20261214t101500-1a2b3c4d".
func WithIDs(fn func() string) Option { return func(d *Dreamer) { d.ids = fn } }

// WithLogger sets a logger; the dreamer is silent without one. It never
// logs note or evidence content.
func WithLogger(l *slog.Logger) Option { return func(d *Dreamer) { d.log = l } }

// WithRedactor sets the secret scanner used to mask evidence and to reject
// ops that write secrets (default redact.New()). Give the
// [memory.Store] the same one ([memory.WithRedactor]).
func WithRedactor(r *redact.Redactor) Option { return func(d *Dreamer) { d.red = r } }

// WithStateScope sets the collection, in the same store, where proposals,
// feedback and evidence cursors are kept (default [DefaultStateScope]).
// Each dreamed collection gets a directory named after its scope, with "+"
// between segments. Dreaming of the state collection itself is refused.
func WithStateScope(s memory.Scope) Option { return func(d *Dreamer) { d.state = s } }

// WithKeepProposals sets how many proposals per collection to keep
// (default [DefaultKeepProposals]); older ones that are no longer open are
// deleted. Their history stays in the state collection's revisions.
func WithKeepProposals(n int) Option { return func(d *Dreamer) { d.keep = n } }

// WithFeedbackLimit sets how many recent feedback records a dream sees
// (default [DefaultFeedbackLimit]; zero or negative for none).
func WithFeedbackLimit(n int) Option { return func(d *Dreamer) { d.feedback = n } }

// WithAuthor sets the author recorded in commits (default "dreamer").
func WithAuthor(a string) Option { return func(d *Dreamer) { d.author = a } }

// DefaultMaxProposalBytes is the default largest stored proposal, the
// store's default note size ([memory.DefaultNoteBytes]).
const DefaultMaxProposalBytes = memory.DefaultNoteBytes

// minProposalBytes is the smallest allowed [WithMaxProposalBytes], and the
// size a proposal is cut to when the store refuses it as too large.
const minProposalBytes = 16 << 10

// WithMaxProposalBytes sets the largest stored proposal (default
// [DefaultMaxProposalBytes], at least 16 KiB). Set it to the store's note
// limit ([memory.Limits]) when that is lower; see [Proposal] for what is
// cut to fit.
func WithMaxProposalBytes(n int) Option { return func(d *Dreamer) { d.maxProposal = n } }

// WithWorkDir sets the directory workspaces are created in (default the
// system temporary directory). A workspace is removed after its dream.
func WithWorkDir(dir string) Option { return func(d *Dreamer) { d.workDir = dir } }

// Plan is one dream request.
type Plan struct {
	// Scope is the collection to consolidate.
	Scope memory.Scope
	// Supersede replaces an open proposal of the collection instead of
	// failing with [ErrDreamOpen].
	Supersede bool
	// AutoMerge commits the proposal right away when every op passed the
	// guardrails. Off by default: proposals wait for review.
	AutoMerge bool
}

// Dreamer consolidates memory collections of a [memory.Store] with a
// [Backend]: it gathers new evidence, asks the backend for ops, checks them
// against the [Guards] and stores the result as a [Proposal] for review.
// Reviewers accept, reject or comment on proposals, and later dreams see that
// feedback.
//
// A Dreamer is safe for concurrent use, and so are several Dreamers, in
// one process or many, sharing a store. Every change to a collection's
// state (a new proposal, a decision, a comment) is one commit that rewrites
// the collection's state file; of two concurrent changes the store keeps
// one, the other is rejected, reads the new state and applies again
// (needing a store with [memory.WithRejectStale]). So at
// most one proposal per collection is open, and exactly one of concurrent
// Accept and Reject calls decides a proposal. A dream that finds another
// dream finished while it ran is not stored ([ErrBusy]); within one Dreamer,
// dreams and reviews of one collection are serialized, so that only happens
// across Dreamers. Run one dream per collection at a time anyway (for
// example with a jobs queue keyed by scope) to avoid paying for a dream that
// is then discarded.
type Dreamer struct {
	store        *memory.Store
	backend      Backend
	sources      []Source
	budget       Budget
	guards       Guards
	instructions string
	reviewer     Reviewer
	now          func() time.Time
	ids          func() string
	log          *slog.Logger
	red          *redact.Redactor
	state        memory.Scope
	keep         int
	feedback     int
	author       string
	workDir      string
	maxProposal  int

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// New returns a Dreamer over store using backend. The store must be created
// with [memory.WithRejectStale]; see the package documentation. It returns an error
// wrapping [ErrInvalidOption] for a nil store or backend, an invalid state
// scope, or sources with invalid or duplicate names.
func New(store *memory.Store, backend Backend, opts ...Option) (*Dreamer, error) {
	d := &Dreamer{
		store:   store,
		backend: backend,
		now:     time.Now,
		red:     redact.New(),
		state:   memory.Scope{DefaultStateScope},
		keep:    DefaultKeepProposals,
		author:  "dreamer",
		locks:   map[string]*sync.Mutex{},

		maxProposal: DefaultMaxProposalBytes,
	}
	d.feedback = DefaultFeedbackLimit
	for _, o := range opts {
		o(d)
	}
	d.budget = d.budget.withDefaults()
	if d.ids == nil {
		d.ids = d.randomID
	}
	switch {
	case store == nil:
		return nil, errf(ErrInvalidOption, "nil store")
	case backend == nil:
		return nil, errf(ErrInvalidOption, "nil backend")
	case d.state.Validate() != nil:
		return nil, errf(ErrInvalidOption, "invalid state scope")
	case d.now == nil || d.red == nil:
		return nil, errf(ErrInvalidOption, "nil clock or redactor")
	case d.keep <= 0:
		return nil, errf(ErrInvalidOption, "keep proposals must be positive")
	case d.maxProposal < minProposalBytes:
		return nil, errf(ErrInvalidOption, "max proposal bytes must be at least %d", minProposalBytes)
	}
	seen := map[string]bool{}
	for _, s := range d.sources {
		if s == nil || !validName(s.Name()) {
			return nil, errf(ErrInvalidOption, "invalid source name")
		}
		switch n := s.Name(); {
		case seen[n]:
			return nil, errf(ErrInvalidOption, "duplicate source %q", n)
		case n == "memory" || n == "feedback" || n == "revision":
			return nil, errf(ErrInvalidOption, "source name %q is reserved", n)
		}
		seen[s.Name()] = true
	}
	return d, nil
}

func (d *Dreamer) randomID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return strings.ToLower(d.now().UTC().Format("20060102T150405")) + "-" + hex.EncodeToString(b[:])
}

// lock serializes work on one collection within this process.
func (d *Dreamer) lock(scope memory.Scope) func() {
	d.mu.Lock()
	l, ok := d.locks[scope.String()]
	if !ok {
		l = &sync.Mutex{}
		d.locks[scope.String()] = l
	}
	d.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (d *Dreamer) checkScope(scope memory.Scope) error {
	if err := scope.Validate(); err != nil {
		return fmt.Errorf("dreamer: %w", err)
	}
	if slices.Equal(scope, d.state) {
		return errf(ErrInvalidOption, "the state collection cannot be dreamed of")
	}
	return nil
}

func (d *Dreamer) logInfo(ctx context.Context, msg string, args ...any) {
	if d.log != nil {
		d.log.InfoContext(ctx, msg, args...)
	}
}

// Run dreams once over plan.Scope: it reads new evidence from the sources,
// runs the backend, checks its ops and stores the outcome as a proposal,
// then advances the evidence cursors (not when the budget ran out). With
// [Plan.AutoMerge] a proposal whose ops all passed is merged at once.
//
// A proposal with no accepted change has [StatusNoChange]. Run returns an
// error wrapping [ErrDreamOpen] while an open proposal waits for review
// (unless [Plan.Supersede]), [ErrBusy] when another dream of the
// collection finished while this one ran, [ErrInvalidOption] or
// [memory.ErrInvalidScope] for a bad plan, or the backend's, a source's or
// the store's error; then nothing is stored and the cursors stay where they
// were. Two cases differ:
//
//   - With AutoMerge, the proposal is stored first. When the merge then fails,
//     Run returns the open proposal together with the error: an error
//     wrapping [ErrStale] when a note the proposal changes was changed in the
//     meantime (reject the proposal, then dream again), or the store's error.
//   - The store must use [memory.WithRejectStale]. A store that merges is
//     detected only when it merges a state commit (another writer committed
//     the same state at the same time), and after that commit landed: Run
//     then returns [ErrInvalidOption], but the proposal is stored and the
//     cursors have moved. Create the store with WithRejectStale before the
//     first dream; this check is a backstop, not a way to probe a store.
func (d *Dreamer) Run(ctx context.Context, plan Plan) (*Proposal, error) {
	if err := d.checkScope(plan.Scope); err != nil {
		return nil, err
	}
	defer d.lock(plan.Scope)()
	st, err := d.loadState(ctx, plan.Scope)
	if err != nil {
		return nil, err
	}
	open := st.open()
	if open != nil && !plan.Supersede {
		return nil, fmt.Errorf("%w: %s", ErrDreamOpen, open.ID)
	}
	id := d.ids()
	if !validName(id) || st.byID(id) != nil {
		return nil, errf(ErrInvalidOption, "proposal ID %q is invalid or not unique", id)
	}
	tr, err := d.store.Checkout(ctx, plan.Scope, "", nil)
	if err != nil {
		return nil, fmt.Errorf("dreamer: checkout: %w", err)
	}
	base := tree{}
	for _, f := range tr.Files {
		base[f.Path] = string(f.Data)
	}
	now := d.now().UTC()
	in, refs, err := d.input(ctx, plan.Scope, tr.Revision, base, st, now)
	if err != nil {
		return nil, err
	}
	cursors, err := d.gather(ctx, in, refs, st.cursors)
	if err != nil {
		return nil, err
	}
	sibRev := map[string]string{}
	for _, c := range in.Conflicts {
		sibRev[c.Sibling] = c.Revision
	}
	in.scratch = newChecker(d.guards, base, refs, d.red, nil)
	in.scratch.siblingRev = sibRev

	out, exhausted, rejected, ops, err := d.dream(ctx, in, base)
	if err != nil {
		return nil, err
	}
	c := newChecker(d.guards, base, refs, d.red, d.reviewer)
	c.siblingRev = sibRev
	if err := c.run(ctx, ops); err != nil {
		return nil, err
	}
	c.finish()

	p := &Proposal{
		ID:              id,
		Scope:           plan.Scope,
		Base:            tr.Revision,
		Created:         now,
		Status:          StatusOpen,
		Report:          d.maskReport(out.Report),
		Accepted:        d.maskOps(c.accepted, false),
		Spend:           out.Spend,
		BudgetExhausted: exhausted,
		Raw:             cut(d.red.Text(out.Raw), d.budget.RawBytes),
	}
	p.Rejected, p.RejectedOmitted = d.storedRejections(append(rejected, c.rejected...))
	for _, e := range in.Evidence {
		e.Text = cut(e.Text, d.budget.ExcerptBytes)
		p.Evidence = append(p.Evidence, e)
	}
	if ch := changes(base, c.cur); len(ch) == 0 {
		p.Status = StatusNoChange
	} else {
		p.BaseBlobs = baseBlobs(tr, c.accepted, ch)
	}
	if err := d.fit(p, d.maxProposal); err != nil {
		return nil, err
	}
	if exhausted {
		cursors = nil
	}
	err = d.store1(ctx, plan, st, open, p, cursors)
	if errors.Is(err, memory.ErrTooLarge) {
		// The store's note limit is below WithMaxProposalBytes: store a
		// minimal proposal rather than read and pay for the same evidence
		// again on the next dream.
		if ferr := d.fit(p, minProposalBytes); ferr != nil {
			return nil, ferr
		}
		err = d.store1(ctx, plan, st, open, p, cursors)
	}
	if err != nil {
		return nil, err
	}
	d.logInfo(ctx, "dreamer: proposal stored", "scope", plan.Scope.String(), "proposal", id,
		"status", string(p.Status), "accepted", len(p.Accepted), "rejected", len(p.Rejected))
	if plan.AutoMerge && p.Status == StatusOpen && len(p.Rejected) == 0 && p.RejectedOmitted == 0 {
		merged, err := d.accept(ctx, plan.Scope, id, nil)
		if err != nil {
			return p, err
		}
		return merged, nil
	}
	return p, nil
}

// store1 stores a dream's proposal, superseding open, and advances the
// cursors. It fails when another dream finished since st was loaded, or a
// proposal became open (other than open, with Supersede).
func (d *Dreamer) store1(ctx context.Context, plan Plan, st *state, open, p *Proposal, cursors map[string][]byte) error {
	_, err := d.update(ctx, plan.Scope, func(cur *state) (*txn, error) {
		if o := cur.open(); o != nil && (open == nil || o.ID != open.ID) {
			return nil, fmt.Errorf("%w: %s (opened while this dream ran)", ErrDreamOpen, o.ID)
		}
		if cur.lastDream != st.lastDream {
			return nil, fmt.Errorf("%w: dream %s of %s finished while this one ran", ErrBusy, cur.lastDream, plan.Scope)
		}
		if open != nil {
			if o := cur.byID(open.ID); o != nil && o.Status == StatusOpen {
				o.Status = StatusSuperseded
				o.Decided = p.Created
			}
		}
		return &txn{add: []*Proposal{p}, cursors: cursors, dream: p.ID, reason: "dream " + p.ID}, nil
	})
	return err
}

// dream runs the backend, in a workspace when it needs one, and returns its
// output and the ops to check.
func (d *Dreamer) dream(ctx context.Context, in *Input, base tree) (out *Output, exhausted bool, rejected []Rejection, ops []Op, err error) {
	ws := ""
	if wb, ok := d.backend.(WorkspaceBackend); ok && wb.Workspace() {
		ws, err = os.MkdirTemp(d.workDir, "dream-")
		if err != nil {
			return nil, false, nil, nil, fmt.Errorf("dreamer: workspace: %w", err)
		}
		defer func() { _ = os.RemoveAll(ws) }()
		if err := writeWorkspace(ws, base); err != nil {
			return nil, false, nil, nil, err
		}
		in.Dir = ws
	}
	out, err = d.backend.Dream(ctx, in)
	if err != nil {
		if !errors.Is(err, ErrBudget) || out == nil {
			return nil, false, nil, nil, fmt.Errorf("dreamer: backend: %w", err)
		}
		exhausted = true
	}
	if out == nil {
		return nil, false, nil, nil, errf(errInternal, "backend returned no output")
	}
	ops = out.Report.Ops
	if ws != "" {
		ops, rejected, err = reconcile(ws, base, ops, d.guards.withDefaults(0).NoteBytes)
		if err != nil {
			return nil, false, nil, nil, err
		}
	}
	return out, exhausted, rejected, ops, nil
}

// input builds the dream input and the citable references.
func (d *Dreamer) input(ctx context.Context, scope memory.Scope, rev string, base tree, st *state, now time.Time) (*Input, map[string]string, error) {
	in := &Input{Scope: scope, Base: rev, Now: now, Instructions: d.instructions, Budget: d.budget}
	refs := map[string]string{}
	fsys := fstest.MapFS{}
	for _, p := range base.paths() {
		in.Files = append(in.Files, File{Path: p, Content: base[p]})
		if strings.HasSuffix(strings.ToLower(p), ".md") {
			fsys[p] = &fstest.MapFile{Data: []byte(base[p])}
		}
	}
	ix, err := memory.BuildIndex(fsys)
	if err != nil {
		return nil, nil, fmt.Errorf("dreamer: index: %w", err)
	}
	in.Index = memory.Render(ix, memory.RenderOptions{MaxBytes: int(min(d.budget.NoteBytes, 1<<30)), OmitPinned: true})
	in.Problems = ix.Problems
	for i := range ix.Notes {
		n := &ix.Notes[i]
		if n.Conflict != "" {
			c := Conflict{Sibling: n.Path, Of: n.Conflict}
			if log, err := d.store.Collection(scope).Log(ctx, n.Path, 1); err == nil && len(log) > 0 {
				c.Revision = log[0].Hash
				refs[RefRevision+c.Revision] = ""
			}
			in.Conflicts = append(in.Conflicts, c)
		}
		if !n.Expires.IsZero() && n.Expires.Before(now) {
			in.Expired = append(in.Expired, n.Path)
		}
	}
	in.Feedback = st.recentFeedback(d.feedback)
	for i := range in.Feedback {
		refs[RefFeedback+in.Feedback[i].ID] = in.Feedback[i].Text
	}
	return in, refs, nil
}

// gather reads new evidence into in and returns the cursors to store.
func (d *Dreamer) gather(ctx context.Context, in *Input, refs map[string]string, cursors map[string][]byte) (map[string][]byte, error) {
	next := map[string][]byte{}
	left := d.budget.MaxEvidenceBytes
	for _, src := range d.sources {
		if left <= 0 {
			break
		}
		name := src.Name()
		items, cur, err := src.Next(ctx, cursors[name], left)
		if err != nil {
			return nil, fmt.Errorf("dreamer: source %s: %w", name, err)
		}
		for _, it := range items {
			it.Source = name
			it.ID = name + ":" + it.ID
			for n := 2; ; n++ {
				if _, dup := refs[it.ID]; !dup {
					break
				}
				it.ID = fmt.Sprintf("%s:%s#%d", name, strings.TrimPrefix(it.ID, name+":"), n)
			}
			it.Text = d.red.Text(it.Text)
			if len(it.Meta) > 0 {
				m := make(map[string]string, len(it.Meta))
				for k, v := range it.Meta {
					m[k] = d.red.Text(v)
				}
				it.Meta = m
			}
			refs[it.ID] = it.Text
			in.Evidence = append(in.Evidence, it)
			left -= int64(len(it.Text))
		}
		next[name] = cur
	}
	return next, nil
}

// maxStoredRejections caps the rejections stored with a proposal.
const maxStoredRejections = 100

// storedRejections masks rejections for storage, keeping only an excerpt
// of each op's content, and caps their number.
func (d *Dreamer) storedRejections(rs []Rejection) ([]Rejection, int) {
	omitted := max(len(rs)-maxStoredRejections, 0)
	rs = rs[:len(rs)-omitted]
	out := make([]Rejection, len(rs))
	for i := range rs {
		op := d.maskOps([]Op{rs[i].Op}, false)[0]
		n := len(rs[i].Op.Content)
		op.Content = cut(op.Content, d.budget.ExcerptBytes)
		out[i] = Rejection{Op: op, Reason: cut(rs[i].Reason, 500), ContentBytes: n}
	}
	return out, omitted
}

// fit cuts p until its stored form is at most limit bytes, noting what was
// dropped. Accepted ops are dropped (as rejections) only as a last resort.
func (d *Dreamer) fit(p *Proposal, limit int) error {
	steps := []struct {
		note string
		do   func()
	}{
		{"raw output dropped", func() { p.Raw = "" }},
		{"evidence excerpts dropped", func() { p.Evidence = nil }},
		{"report ops dropped (see accepted and rejected)", func() { p.Report.Ops = nil }},
		{"rejected op content and citations dropped", func() {
			for i := range p.Rejected {
				p.Rejected[i].Op.Content = ""
				p.Rejected[i].Op.Evidence = nil
				p.Rejected[i].Op.Reason = ""
			}
		}},
		{"findings dropped", func() { p.Report.Findings = nil }},
		{"accepted ops rejected: the proposal is too large to store", func() {
			var rs []Rejection
			for i := range p.Accepted {
				op := &p.Accepted[i]
				rs = append(rs, Rejection{Op: Op{Kind: op.Kind, Path: op.Path, From: op.From}, Reason: "proposal too large to store", ContentBytes: len(op.Content)})
			}
			p.Rejected = append(rs, p.Rejected...)
			p.Accepted = nil
			if p.Status == StatusOpen {
				p.Status = StatusNoChange
			}
		}},
		{"rejections dropped", func() {
			p.RejectedOmitted += len(p.Rejected)
			p.Rejected = nil
		}},
		{"summary cut", func() { p.Report.Summary = cut(p.Report.Summary, 1<<10) }},
	}
	for _, s := range steps {
		data, err := encode(p)
		if err != nil {
			return err
		}
		if len(data) <= limit-1024 {
			return nil
		}
		s.do()
		p.Notes = append(p.Notes, s.note)
	}
	data, err := encode(p)
	if err != nil {
		return err
	}
	if len(data) > limit-1024 {
		return errf(errInternal, "proposal %s is %d bytes after cutting", p.ID, len(data))
	}
	return nil
}

func (d *Dreamer) maskOps(ops []Op, dropContent bool) []Op {
	out := make([]Op, len(ops))
	for i := range ops {
		op := ops[i]
		op.Reason = d.red.Text(op.Reason)
		op.Flag = d.red.Text(op.Flag)
		if dropContent {
			op.Content = ""
		} else {
			op.Content = d.red.Text(op.Content)
		}
		op.Evidence = d.maskRefs(op.Evidence)
		out[i] = op
	}
	return out
}

func (d *Dreamer) maskRefs(refs []Ref) []Ref {
	out := make([]Ref, len(refs))
	for i, r := range refs {
		out[i] = Ref{ID: d.red.Text(r.ID), Quote: d.red.Text(r.Quote)}
	}
	return out
}

// maskReport masks secrets in a report and drops op content, which the
// proposal keeps in its accepted and rejected ops.
func (d *Dreamer) maskReport(r Report) Report {
	r.Summary = d.red.Text(r.Summary)
	r.Ops = d.maskOps(r.Ops, true)
	f := make([]Finding, len(r.Findings))
	for i, x := range r.Findings {
		f[i] = Finding{Kind: x.Kind, Text: d.red.Text(x.Text), Evidence: d.maskRefs(x.Evidence)}
	}
	r.Findings = f
	return r
}
