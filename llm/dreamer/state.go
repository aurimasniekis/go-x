package dreamer

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// state is what the state collection holds about one dreamed collection.
type state struct {
	dir       string
	rev       string
	proposals []*Proposal // newest first
	cursors   map[string][]byte
}

func (st *state) open() *Proposal {
	for _, p := range st.proposals {
		if p.Status == StatusOpen {
			return p
		}
	}
	return nil
}

func (st *state) byID(id string) *Proposal {
	for _, p := range st.proposals {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// recentFeedback returns up to n feedback records, newest first.
func (st *state) recentFeedback(n int) []PastFeedback {
	var out []PastFeedback
	for _, p := range st.proposals {
		for _, f := range slices.Backward(p.Feedback) {
			pf := PastFeedback{FeedbackRecord: f, Proposal: p.ID, Summary: p.Report.Summary}
			idx := f.Ops
			if len(idx) == 0 {
				for j := range p.Accepted {
					idx = append(idx, j)
				}
			}
			for _, j := range idx {
				if j >= 0 && j < len(p.Accepted) {
					op := p.Accepted[j]
					op.Content = ""
					pf.Ops = append(pf.Ops, op)
				}
			}
			out = append(out, pf)
		}
	}
	slices.SortStableFunc(out, func(a, b PastFeedback) int { return b.At.Compare(a.At) })
	if len(out) > n {
		out = out[:max(n, 0)]
	}
	return out
}

// stateDir is the directory of scope's state in the state collection.
func stateDir(scope memory.Scope) string { return strings.Join(scope, "+") }

func proposalPath(dir, id string) string { return dir + "/proposals/" + id + ".json" }

func cursorPath(dir string) string { return dir + "/cursors.json" }

// loadState reads scope's state from the head of the state collection.
// Files with a "~" (conflict siblings of concurrent writers) are ignored.
func (d *Dreamer) loadState(ctx context.Context, scope memory.Scope) (*state, error) {
	st := &state{dir: stateDir(scope), cursors: map[string][]byte{}}
	col := d.store.Collection(d.state)
	snap, err := col.Snapshot(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("dreamer: state: %w", err)
	}
	st.rev = snap.Revision
	for _, f := range snap.Files {
		if !strings.HasPrefix(f.Path, st.dir+"/") || strings.Contains(f.Path, "~") {
			continue
		}
		data, err := col.ReadFile(ctx, st.rev, f.Path)
		if err != nil {
			return nil, fmt.Errorf("dreamer: state: %w", err)
		}
		switch {
		case f.Path == cursorPath(st.dir):
			if err := json.Unmarshal(data, &st.cursors); err != nil {
				return nil, fmt.Errorf("dreamer: state: %w: cursors: %w", memory.ErrCorrupt, err)
			}
		case path.Dir(f.Path) == st.dir+"/proposals" && path.Ext(f.Path) == ".json":
			p := &Proposal{}
			if err := json.Unmarshal(data, p); err != nil {
				return nil, fmt.Errorf("dreamer: state: %w: %s: %w", memory.ErrCorrupt, f.Path, err)
			}
			st.proposals = append(st.proposals, p)
		}
	}
	slices.SortFunc(st.proposals, func(a, b *Proposal) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.ID, a.ID))
	})
	return st, nil
}

// saveState writes changed proposals and, when not nil, new cursors in one
// commit, and prunes old decided proposals.
func (d *Dreamer) saveState(ctx context.Context, st *state, upd []*Proposal, cursors map[string][]byte, reason string) error {
	var ch []memory.Change
	for _, p := range upd {
		data, err := json.Marshal(p)
		if err != nil {
			return fmt.Errorf("dreamer: %w", err)
		}
		ch = append(ch, memory.Change{Op: memory.OpPut, Path: proposalPath(st.dir, p.ID), Data: data})
		if st.byID(p.ID) == nil {
			st.proposals = append(st.proposals, p)
		}
	}
	if cursors != nil {
		merged := make(map[string][]byte, len(st.cursors)+len(cursors))
		maps.Copy(merged, st.cursors)
		maps.Copy(merged, cursors)
		data, err := json.Marshal(merged)
		if err != nil {
			return fmt.Errorf("dreamer: %w", err)
		}
		ch = append(ch, memory.Change{Op: memory.OpPut, Path: cursorPath(st.dir), Data: data})
		st.cursors = merged
	}
	slices.SortFunc(st.proposals, func(a, b *Proposal) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.ID, a.ID))
	})
	kept := st.proposals[:0]
	for i, p := range st.proposals {
		if i >= d.keep && p.Status != StatusOpen && !slices.Contains(upd, p) {
			ch = append(ch, memory.Change{Op: memory.OpDelete, Path: proposalPath(st.dir, p.ID)})
			continue
		}
		kept = append(kept, p)
	}
	st.proposals = kept
	res, err := d.store.Commit(ctx, d.state, st.rev, ch, memory.Meta{Author: d.author, Reason: reason})
	if err != nil {
		return fmt.Errorf("dreamer: state: %w", err)
	}
	st.rev = res.Revision
	return nil
}

// Proposals returns the stored proposals of scope, newest first.
func (d *Dreamer) Proposals(ctx context.Context, scope memory.Scope) ([]*Proposal, error) {
	if err := d.checkScope(scope); err != nil {
		return nil, err
	}
	st, err := d.loadState(ctx, scope)
	if err != nil {
		return nil, err
	}
	return st.proposals, nil
}

// Proposal returns one proposal of scope, or an error wrapping [ErrNotFound].
func (d *Dreamer) Proposal(ctx context.Context, scope memory.Scope, id string) (*Proposal, error) {
	ps, err := d.Proposals(ctx, scope)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.ID == id {
			return p, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
}

// review loads a proposal under the collection's lock and runs fn on it.
func (d *Dreamer) review(ctx context.Context, scope memory.Scope, id string, fn func(st *state, p *Proposal) error) (*Proposal, error) {
	if err := d.checkScope(scope); err != nil {
		return nil, err
	}
	defer d.lock(scope)()
	st, err := d.loadState(ctx, scope)
	if err != nil {
		return nil, err
	}
	p := st.byID(id)
	if p == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err := fn(st, p); err != nil {
		return nil, err
	}
	return p, nil
}

func (d *Dreamer) record(p *Proposal, v Verdict, f Feedback) *FeedbackRecord {
	return &FeedbackRecord{
		ID:      p.ID + "." + strconv.Itoa(len(p.Feedback)+1),
		Verdict: v,
		Author:  d.red.Text(f.Author),
		Text:    d.red.Text(f.Text),
		Ops:     slices.Clone(f.Ops),
		At:      d.now().UTC(),
	}
}

func checkOps(p *Proposal, ops []int) error {
	for i, j := range ops {
		if j < 0 || j >= len(p.Accepted) || slices.Contains(ops[:i], j) {
			return errf(ErrInvalidOption, "op index %d is out of range or repeated", j)
		}
	}
	return nil
}

// Accept merges an open proposal into its collection, the same three-way
// merge as any session commit, and records the feedback. With f.Ops, only
// those accepted ops are merged, applied in order to the proposal's base;
// an op that needs an op left out fails with [ErrInvalidOption].
//
// It returns the updated proposal, or an error wrapping [ErrNotFound],
// [ErrDecided] (not open), [ErrInvalidOption], or the store's error (such
// as [memory.ErrNotFound] when the base revision of a partial accept was
// removed by retention). The merge commit is idempotent, so Accept can be
// retried after a failure.
func (d *Dreamer) Accept(ctx context.Context, scope memory.Scope, id string, f Feedback) (*Proposal, error) {
	return d.review(ctx, scope, id, func(st *state, p *Proposal) error {
		if p.Status != StatusOpen {
			return fmt.Errorf("%w: %s is %s", ErrDecided, p.ID, p.Status)
		}
		if err := checkOps(p, f.Ops); err != nil {
			return err
		}
		return d.merge(ctx, st, p, f.Ops, d.record(p, VerdictAccept, f))
	})
}

// merge commits p (or the ops at idx) and stores it as merged.
func (d *Dreamer) merge(ctx context.Context, st *state, p *Proposal, idx []int, rec *FeedbackRecord) error {
	ch := p.Changes
	key := "dream-" + p.ID
	if len(idx) > 0 {
		tr, err := d.store.Checkout(ctx, p.Scope, p.Base, nil)
		if err != nil {
			return fmt.Errorf("dreamer: checkout: %w", err)
		}
		base := tree{}
		for _, f := range tr.Files {
			base[f.Path] = string(f.Data)
		}
		t := base.clone()
		var parts []string
		for _, j := range idx {
			op := p.Accepted[j]
			if r := t.apply(&op); r != "" {
				return errf(ErrInvalidOption, "op %d does not apply without the ops left out: %s", j, r)
			}
			parts = append(parts, strconv.Itoa(j))
		}
		ch = changes(base, t)
		key += "-" + strings.Join(parts, ".")
	}
	summary := strings.Join(strings.Fields(p.Report.Summary), " ")
	res, err := d.store.Commit(ctx, p.Scope, p.Base, ch, memory.Meta{
		Key: key, Session: "dream-" + p.ID, Author: d.author,
		Reason: cut("dream "+p.ID+": "+summary, 200),
	})
	if err != nil {
		return fmt.Errorf("dreamer: merge: %w", err)
	}
	p.Status = StatusMerged
	p.Revision = res.Revision
	p.Decided = d.now().UTC()
	if rec != nil {
		p.Feedback = append(p.Feedback, *rec)
	}
	if err := d.saveState(ctx, st, []*Proposal{p}, nil, "merge "+p.ID); err != nil {
		return err
	}
	d.logInfo(ctx, "dreamer: proposal merged", "scope", p.Scope.String(), "proposal", p.ID, "revision", res.Revision)
	return nil
}

// Reject closes an open proposal without merging it and records the
// feedback, which later dreams see. It returns an error wrapping
// [ErrNotFound], [ErrDecided] or [ErrInvalidOption], or the store's error.
func (d *Dreamer) Reject(ctx context.Context, scope memory.Scope, id string, f Feedback) (*Proposal, error) {
	return d.review(ctx, scope, id, func(st *state, p *Proposal) error {
		if p.Status != StatusOpen {
			return fmt.Errorf("%w: %s is %s", ErrDecided, p.ID, p.Status)
		}
		if err := checkOps(p, f.Ops); err != nil {
			return err
		}
		p.Feedback = append(p.Feedback, *d.record(p, VerdictReject, f))
		p.Status = StatusRejected
		p.Decided = d.now().UTC()
		return d.saveState(ctx, st, []*Proposal{p}, nil, "reject "+p.ID)
	})
}

// Comment records feedback on a proposal of any status without deciding
// it. Later dreams see it. It returns an error wrapping [ErrNotFound] or
// [ErrInvalidOption] (f.Text empty, or bad op indexes), or the store's
// error.
func (d *Dreamer) Comment(ctx context.Context, scope memory.Scope, id string, f Feedback) (*Proposal, error) {
	if strings.TrimSpace(f.Text) == "" {
		return nil, errf(ErrInvalidOption, "empty comment")
	}
	return d.review(ctx, scope, id, func(st *state, p *Proposal) error {
		if err := checkOps(p, f.Ops); err != nil {
			return err
		}
		p.Feedback = append(p.Feedback, *d.record(p, VerdictComment, f))
		return d.saveState(ctx, st, []*Proposal{p}, nil, "comment "+p.ID)
	})
}

// Schedule is what [Due] decides on. [Dreamer.Schedule] fills LastRun and
// Open; the host adds what it knows about activity.
type Schedule struct {
	// LastRun is when the last dream of the collection ran; zero if never.
	LastRun time.Time
	// Open is set while a proposal waits for review.
	Open bool
	// LastActivity is when an agent last used the collection, if known.
	LastActivity time.Time
	// PendingBytes is how much new evidence is waiting, if known.
	PendingBytes int64
}

// Trigger says when a collection is due for a dream. Zero fields do not
// constrain.
type Trigger struct {
	// Every is the least time between dreams.
	Every time.Duration
	// MinEvidenceBytes is the least new evidence worth a dream.
	MinEvidenceBytes int64
	// IdleFor is how long the collection must have been idle.
	IdleFor time.Duration
}

// Due reports whether a collection is due for a dream at now: no proposal
// waits for review, and every condition of t holds. It is a pure function;
// the library schedules nothing itself.
func Due(s Schedule, now time.Time, t Trigger) bool {
	switch {
	case s.Open:
		return false
	case t.Every > 0 && !s.LastRun.IsZero() && now.Sub(s.LastRun) < t.Every:
		return false
	case s.PendingBytes < t.MinEvidenceBytes:
		return false
	case t.IdleFor > 0 && !s.LastActivity.IsZero() && now.Sub(s.LastActivity) < t.IdleFor:
		return false
	}
	return true
}

// Schedule returns the dream schedule state of scope: when it last ran and
// whether a proposal is open.
func (d *Dreamer) Schedule(ctx context.Context, scope memory.Scope) (Schedule, error) {
	ps, err := d.Proposals(ctx, scope)
	if err != nil {
		return Schedule{}, err
	}
	var s Schedule
	for _, p := range ps {
		if p.Created.After(s.LastRun) {
			s.LastRun = p.Created
		}
		if p.Status == StatusOpen {
			s.Open = true
		}
	}
	return s, nil
}
