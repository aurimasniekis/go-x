package dreamer

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	mrand "math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// The state of one dreamed collection is a directory of the state
// collection:
//
//   - <dir>/state.json holds everything that changes: each proposal's
//     status and review, and the evidence cursors. Every change rewrites it,
//     with a fresh token, in one commit. The store must reject stale writes
//     ([memory.WithRejectStale]), so of two writers that start from the same
//     state exactly one commits: the other gets an error wrapping
//     [memory.ErrConflict], and nothing of its commit is written. The loser
//     reads the new state and runs its change again, after a short backoff,
//     so every check (one open proposal, a proposal still open when it is
//     accepted or rejected) holds across Dreamer values and processes.
//   - <dir>/proposals/<id>.json holds a proposal's body: what the dream
//     produced. It is written once, in the commit that adds the proposal to
//     state.json, and a body that state.json does not list is ignored.

// stateRetries is how many times a state change is tried when it keeps
// losing to concurrent writers. The wait between tries grows from
// retryBase to at most retryMax, with jitter.
const (
	stateRetries = 8
	retryBase    = 2 * time.Millisecond
	retryMax     = 50 * time.Millisecond
)

// maxStateBytes is the size at which older decided proposals are dropped
// from state.json. The proposal that the current change decided is never
// dropped, and open or merging proposals are bounded by the feedback limits
// below instead.
const maxStateBytes = 256 << 10

// maxFeedbackRecords and maxFeedbackBytes bound the feedback kept per
// proposal: the oldest records are dropped first (and counted in
// [Proposal.FeedbackDropped]); the newest record is always kept.
const (
	maxFeedbackRecords = 50
	maxFeedbackBytes   = 32 << 10
)

// stateFile is the content of state.json.
type stateFile struct {
	Token     string            `json:"write"`
	LastDream string            `json:"last_dream,omitempty"`
	Cursors   map[string][]byte `json:"cursors,omitempty"`
	Proposals []record          `json:"proposals,omitempty"`
}

// record is the mutable part of a proposal.
type record struct {
	ID         string           `json:"id"`
	Created    time.Time        `json:"created"`
	Status     Status           `json:"status"`
	Decided    time.Time        `json:"decided,omitzero"`
	MergeOps   []int            `json:"merge_ops,omitempty"`
	MergeToken string           `json:"attempt,omitempty"`
	Revision   string           `json:"revision,omitempty"`
	Siblings   []string         `json:"siblings,omitempty"`
	MergeNotes []string         `json:"merge_notes,omitempty"`
	Feedback   []FeedbackRecord `json:"feedback,omitempty"`
	FbDropped  int              `json:"feedback_dropped,omitempty"`
}

func recordOf(p *Proposal) record {
	return record{
		ID: p.ID, Created: p.Created, Status: p.Status, Decided: p.Decided, MergeOps: p.MergeOps, MergeToken: p.mergeToken,
		Revision: p.Revision, Siblings: p.Siblings, MergeNotes: p.MergeNotes, Feedback: p.Feedback,
		FbDropped: p.FeedbackDropped,
	}
}

func (r *record) applyTo(p *Proposal) {
	p.ID, p.Created, p.Status, p.Decided, p.MergeOps = r.ID, r.Created, r.Status, r.Decided, r.MergeOps
	p.Revision, p.Siblings, p.MergeNotes, p.Feedback = r.Revision, r.Siblings, r.MergeNotes, r.Feedback
	p.FeedbackDropped, p.mergeToken = r.FbDropped, r.MergeToken
}

// state is what the state collection holds about one dreamed collection.
type state struct {
	dir       string
	rev       string
	lastDream string
	files     map[string]bool // the files below dir
	proposals []*Proposal     // newest first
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

func sortProposals(ps []*Proposal) {
	slices.SortFunc(ps, func(a, b *Proposal) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.ID, a.ID))
	})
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

func statePath(dir string) string { return dir + "/state.json" }

// encode marshals v as one line of JSON without HTML escaping.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, fmt.Errorf("dreamer: %w", err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte{'\n'}), nil
}

// loadState reads scope's state from the head of the state collection.
func (d *Dreamer) loadState(ctx context.Context, scope memory.Scope) (*state, error) {
	st := &state{dir: stateDir(scope), cursors: map[string][]byte{}, files: map[string]bool{}}
	col := d.store.Collection(d.state)
	snap, err := col.Snapshot(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("dreamer: state: %w", err)
	}
	st.rev = snap.Revision
	for _, f := range snap.Files {
		if strings.HasPrefix(f.Path, st.dir+"/") {
			st.files[f.Path] = true
		}
	}
	if !st.files[statePath(st.dir)] {
		return st, nil
	}
	data, err := col.ReadFile(ctx, st.rev, statePath(st.dir))
	if err != nil {
		return nil, fmt.Errorf("dreamer: state: %w", err)
	}
	var sf stateFile
	if err := json.Unmarshal(data, &sf); err != nil {
		return nil, fmt.Errorf("dreamer: state: %w: %s: %w", memory.ErrCorrupt, statePath(st.dir), err)
	}
	st.lastDream = sf.LastDream
	if sf.Cursors != nil {
		st.cursors = sf.Cursors
	}
	for i := range sf.Proposals {
		r := &sf.Proposals[i]
		p := &Proposal{}
		bp := proposalPath(st.dir, r.ID)
		if st.files[bp] {
			body, err := col.ReadFile(ctx, st.rev, bp)
			if err != nil {
				return nil, fmt.Errorf("dreamer: state: %w", err)
			}
			if err := json.Unmarshal(body, p); err != nil {
				return nil, fmt.Errorf("dreamer: state: %w: %s: %w", memory.ErrCorrupt, bp, err)
			}
		}
		r.applyTo(p)
		st.proposals = append(st.proposals, p)
	}
	sortProposals(st.proposals)
	return st, nil
}

// txn is one change to a collection's state, made by an [update] function
// on the loaded state.
type txn struct {
	// add are new proposals, whose bodies are written.
	add []*Proposal
	// cursors, when not nil, are merged into the stored cursors.
	cursors map[string][]byte
	// dream, when set, is recorded as the last dream.
	dream  string
	reason string
	// pin is a proposal that the pruning must keep: the one this change
	// decided, so that its feedback reaches later dreams.
	pin string
}

// update loads scope's state, lets fn change it and commits the change as
// one state commit. When the commit is rejected because a concurrent writer
// changed the state first ([memory.ErrConflict]; nothing was written), update
// waits a little, reads the new state and runs fn again, at most
// [stateRetries] times, then fails with an error wrapping [memory.ErrBusy].
// fn returning a nil txn writes nothing. update returns the state as
// committed.
func (d *Dreamer) update(ctx context.Context, scope memory.Scope, fn func(st *state) (*txn, error)) (*state, error) {
	for attempt := range stateRetries {
		if attempt > 0 {
			if err := sleep(ctx, retryDelay(attempt)); err != nil {
				return nil, err
			}
		}
		st, err := d.loadState(ctx, scope)
		if err != nil {
			return nil, err
		}
		tx, err := fn(st)
		if err != nil || tx == nil {
			return st, err
		}
		ch, err := d.stateChanges(st, tx)
		if err != nil {
			return nil, err
		}
		res, err := d.store.Commit(ctx, d.state, st.rev, ch, memory.Meta{Author: d.author, Reason: tx.reason, Session: "dreamer"})
		switch {
		case errors.Is(err, memory.ErrConflict):
			continue
		case err != nil:
			return nil, fmt.Errorf("dreamer: state: %w", err)
		case res.Merged || len(res.Siblings) > 0:
			return nil, errf(ErrInvalidOption, "the store merged a state commit: create it with memory.WithRejectStale")
		}
		st.rev = res.Revision
		return st, nil
	}
	return nil, fmt.Errorf("%w: state of %s: %w: rejected as stale %d times", ErrBusy, scope, memory.ErrBusy, stateRetries)
}

// retryDelay is the wait before try number attempt (1 is the first retry):
// exponential, capped, and randomized between half and all of it.
func retryDelay(attempt int) time.Duration {
	d := min(retryBase<<min(attempt, 10), retryMax)
	return d/2 + mrand.N(d/2+1) //nolint:gosec // jitter, not security
}

// sleep waits for dur or until ctx ends, and returns ctx's error then.
func sleep(ctx context.Context, dur time.Duration) error {
	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("dreamer: %w", context.Cause(ctx))
	case <-t.C:
		return nil
	}
}

func newToken() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// stateChanges applies tx to st and returns the commit that stores it:
// the new bodies, the state file, and the deletion of pruned bodies.
func (d *Dreamer) stateChanges(st *state, tx *txn) ([]memory.Change, error) {
	var ch []memory.Change
	for _, p := range tx.add {
		if st.byID(p.ID) != nil {
			return nil, errf(ErrInvalidOption, "proposal ID %q is not unique", p.ID)
		}
		body, err := encode(p)
		if err != nil {
			return nil, err
		}
		// Base Absent: the body is new. A rejected commit writes nothing,
		// so no earlier attempt left one.
		ch = append(ch, memory.Change{Op: memory.OpPut, Path: proposalPath(st.dir, p.ID), Data: body, Base: memory.Absent})
		st.proposals = append(st.proposals, p)
	}
	if tx.cursors != nil {
		merged := maps.Clone(st.cursors)
		maps.Copy(merged, tx.cursors)
		st.cursors = merged
	}
	if tx.dream != "" {
		st.lastDream = tx.dream
	}
	sortProposals(st.proposals)
	sf := stateFile{Token: newToken(), LastDream: st.lastDream, Cursors: st.cursors}
	for _, p := range st.proposals {
		sf.Proposals = append(sf.Proposals, recordOf(p))
	}
	// Prune decided proposals beyond the kept number, then the oldest
	// decided ones while the state file is too large.
	keep := func(i int) bool {
		return i < d.keep || !decided(st.proposals[i].Status) || st.proposals[i].ID == tx.pin
	}
	drop := map[int]bool{}
	for i := range st.proposals {
		if !keep(i) {
			drop[i] = true
		}
	}
	var data []byte
	for {
		var recs []record
		for i := range sf.Proposals {
			if !drop[i] {
				recs = append(recs, sf.Proposals[i])
			}
		}
		out := sf
		out.Proposals = recs
		var err error
		if data, err = encode(out); err != nil {
			return nil, err
		}
		if len(data) <= maxStateBytes {
			break
		}
		last := -1
		for j, p := range slices.Backward(st.proposals) {
			if !drop[j] && decided(p.Status) && p.ID != tx.pin {
				last = j
				break
			}
		}
		if last < 0 {
			break
		}
		drop[last] = true
	}
	kept := st.proposals[:0:0]
	for i, p := range st.proposals {
		if drop[i] {
			if bp := proposalPath(st.dir, p.ID); st.files[bp] {
				ch = append(ch, memory.Change{Op: memory.OpDelete, Path: bp})
			}
			continue
		}
		kept = append(kept, p)
	}
	st.proposals = kept
	ch = append(ch, memory.Change{Op: memory.OpPut, Path: statePath(st.dir), Data: data})
	return ch, nil
}

func decided(s Status) bool { return s != StatusOpen && s != StatusMerging }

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

// review changes one proposal of scope with fn and stores the result.
func (d *Dreamer) review(ctx context.Context, scope memory.Scope, id, reason string, fn func(p *Proposal) error) (*Proposal, error) {
	if err := d.checkScope(scope); err != nil {
		return nil, err
	}
	defer d.lock(scope)()
	st, err := d.update(ctx, scope, func(st *state) (*txn, error) {
		p := st.byID(id)
		if p == nil {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		if err := fn(p); err != nil {
			return nil, err
		}
		return &txn{reason: reason + " " + id, pin: id}, nil
	})
	if err != nil {
		return nil, err
	}
	return st.byID(id), nil
}

// FeedbackBytes is the longest stored feedback text; longer text is cut.
const FeedbackBytes = 4 << 10

// addFeedback appends a record to p and drops the oldest ones beyond the
// per-proposal limits.
func (d *Dreamer) addFeedback(p *Proposal, v Verdict, f *Feedback) {
	p.Feedback = append(p.Feedback, d.record(p, v, f))
	size := 0
	for _, r := range p.Feedback {
		size += len(r.Text) + len(r.Author) + 64
	}
	drop := 0
	for drop < len(p.Feedback)-1 && (len(p.Feedback)-drop > maxFeedbackRecords || size > maxFeedbackBytes) {
		r := p.Feedback[drop]
		size -= len(r.Text) + len(r.Author) + 64
		drop++
	}
	if drop > 0 {
		p.Feedback = slices.Clone(p.Feedback[drop:])
		p.FeedbackDropped += drop
	}
}

func (d *Dreamer) record(p *Proposal, v Verdict, f *Feedback) FeedbackRecord {
	return FeedbackRecord{
		ID:      p.ID + "." + strconv.Itoa(p.FeedbackDropped+len(p.Feedback)+1),
		Verdict: v,
		Author:  cut(d.red.Text(f.Author), 200),
		Text:    cut(d.red.Text(f.Text), FeedbackBytes),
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

// Accept merges an open proposal into its collection and records the
// feedback. With f.Ops, only those accepted ops are merged, applied in order
// to the proposal's base.
//
// The merge is a commit onto the proposal's base that the store checks like
// a git push (the store must use [memory.WithRejectStale]): changes to
// notes that nobody touched since the base land, even when the collection
// has moved on, but when a note the proposal changes was changed since the
// base, nothing is merged. Accept then gives the proposal back to review
// (open, ready to be rejected, so that the next dream sees the current notes)
// and returns an error wrapping [ErrStale] and [memory.ErrConflict].
//
// Before merging, Accept checks the stored ops against the guardrails
// again (the current [Guards], the base's and the head's [PolicyFile], and
// the index check for a partial accept), so a proposal edited in the state
// collection cannot write protected notes; it does not check citations
// again, nor call the [Reviewer]. An op that fails, or that needs an op left
// out, fails Accept with [ErrInvalidOption].
//
// Notes that an op only cites ("memory:<path>" evidence) are not checked: the
// store has no read-set precondition, so an edit to a cited note during
// review does not make the proposal stale. When the proposal's base revision
// has been removed by maintenance, the versions stored at Run
// ([Proposal.BaseBlobs]) stand in for it, so a note changed during review is
// still detected; a proposal stored by an earlier version has none, and then
// fails with [ErrStale].
//
// Accept first marks the proposal [StatusMerging], which only one of
// several concurrent Accept and Reject calls (in any process) can do, then
// commits the changes and marks it merged. The merge commit is idempotent:
// when Accept fails after the mark, the proposal stays merging and Accept
// can be called again to finish.
//
// It returns the updated proposal, or an error wrapping [ErrNotFound],
// [ErrDecided] (not open or merging), [ErrInvalidOption], [ErrStale], or the
// store's error.
func (d *Dreamer) Accept(ctx context.Context, scope memory.Scope, id string, f Feedback) (*Proposal, error) {
	if err := d.checkScope(scope); err != nil {
		return nil, err
	}
	defer d.lock(scope)()
	return d.accept(ctx, scope, id, &f)
}

// accept merges proposal id; f nil is an auto-merge, which records no
// feedback.
func (d *Dreamer) accept(ctx context.Context, scope memory.Scope, id string, f *Feedback) (*Proposal, error) {
	st, err := d.loadState(ctx, scope)
	if err != nil {
		return nil, err
	}
	p := st.byID(id)
	if p == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	var ops []int
	switch p.Status {
	case StatusOpen:
		if f != nil {
			if err := checkOps(p, f.Ops); err != nil {
				return nil, err
			}
			ops = f.Ops
		}
	case StatusMerging:
		if err := checkOps(p, p.MergeOps); err != nil {
			// The stored ops cannot be merged, so nothing landed: give the
			// proposal back to review.
			err = fmt.Errorf("%w: %s: merge_ops: %w", memory.ErrCorrupt, p.ID, err)
			if rerr := d.reopen(ctx, scope, id, p.mergeToken); rerr != nil {
				err = errors.Join(err, rerr)
			}
			return nil, err
		}
		ops = p.MergeOps
		// A merge commit that already landed is only marked: the guards
		// are not run again on the changes it made.
		if rev, ok, err := d.landed(ctx, p.Scope, mergeKey(p, ops)); err != nil {
			return nil, err
		} else if ok {
			return d.markMerged(ctx, scope, p, rev, nil)
		}
	default:
		return nil, fmt.Errorf("%w: %s is %s", ErrDecided, p.ID, p.Status)
	}
	ch, base, err := d.prepare(ctx, p, ops)
	if err != nil {
		if p.Status == StatusMerging {
			// The merge never landed and the guardrails no longer allow it:
			// give the proposal back to review, so that it can be closed.
			if rerr := d.reopen(ctx, scope, id, p.mergeToken); rerr != nil {
				return nil, errors.Join(err, rerr)
			}
			err = fmt.Errorf("%w (the proposal is open again)", err)
		}
		return nil, err
	}
	token := p.mergeToken
	if p.Status == StatusOpen {
		token = ""
		if _, err := d.update(ctx, scope, func(st *state) (*txn, error) {
			q := st.byID(id)
			if q == nil {
				return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
			}
			if q.Status != StatusOpen {
				return nil, fmt.Errorf("%w: %s is %s", ErrDecided, q.ID, q.Status)
			}
			q.Status = StatusMerging
			q.MergeOps = slices.Clone(ops)
			q.mergeToken = newToken()
			token = q.mergeToken
			q.Decided = d.now().UTC()
			if f != nil {
				d.addFeedback(q, VerdictAccept, f)
			}
			return &txn{reason: "accept " + id}, nil
		}); err != nil {
			return nil, err
		}
	}
	key := mergeKey(p, ops)
	summary := strings.Join(strings.Fields(p.Report.Summary), " ")
	res, err := d.store.Commit(ctx, p.Scope, base, ch, memory.Meta{
		Key: key, Session: "dream-" + p.ID, Author: d.author,
		Reason: cut("dream "+p.ID+": "+summary, 200),
	})
	if errors.Is(err, memory.ErrConflict) {
		// Nothing landed: a note the proposal changes was changed since its
		// base. Give the proposal back to review, so that it can be closed.
		err = fmt.Errorf("%w: %s: %w (the proposal is open again)", ErrStale, p.ID, err)
		if rerr := d.reopen(ctx, scope, id, token); rerr != nil {
			err = errors.Join(err, rerr)
		}
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("dreamer: merge (the proposal stays merging; accept again to finish): %w", err)
	}
	return d.markMerged(ctx, scope, p, res.Revision, res.Notes)
}

// reopen returns a merging proposal to open, with the decision time cleared.
// The feedback recorded by the Accept stays. It acts only on the merge
// attempt that token names (the one the merging mark was made with): a late
// reopen of an older attempt finds another token, or none, and writes
// nothing, so that it cannot undo the mark of a newer Accept.
func (d *Dreamer) reopen(ctx context.Context, scope memory.Scope, id, token string) error {
	_, err := d.update(ctx, scope, func(st *state) (*txn, error) {
		q := st.byID(id)
		if q == nil || q.Status != StatusMerging || q.mergeToken != token {
			return nil, nil //nolint:nilnil // a nil txn writes nothing: someone else decided, or a newer attempt runs
		}
		q.Status = StatusOpen
		q.MergeOps = nil
		q.mergeToken = ""
		q.Decided = time.Time{}
		return &txn{reason: "reopen " + id}, nil
	})
	return err
}

// mergeKey is the idempotency key of the merge commit of p's ops.
func mergeKey(p *Proposal, ops []int) string {
	key := "dream-" + p.ID
	if len(ops) > 0 {
		parts := make([]string, len(ops))
		for i, j := range ops {
			parts[i] = strconv.Itoa(j)
		}
		key += "-" + strings.Join(parts, ".")
	}
	return key
}

// landed returns the revision of the commit with idempotency key, if the
// collection of scope has one.
func (d *Dreamer) landed(ctx context.Context, scope memory.Scope, key string) (string, bool, error) {
	log, err := d.store.Collection(scope).Log(ctx, "", 0)
	if err != nil {
		return "", false, fmt.Errorf("dreamer: log: %w", err)
	}
	for i := range log {
		if log[i].Key == key {
			return log[i].Hash, true, nil
		}
	}
	return "", false, nil
}

// markMerged records that the merge of p landed at revision.
func (d *Dreamer) markMerged(ctx context.Context, scope memory.Scope, p *Proposal, revision string, notes []string) (*Proposal, error) {
	id := p.ID
	st, err := d.update(ctx, scope, func(st *state) (*txn, error) {
		q := st.byID(id)
		switch {
		case q == nil:
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		case q.Status == StatusMerged:
			return nil, nil //nolint:nilnil // a nil txn writes nothing: already merged
		case q.Status != StatusMerging:
			return nil, fmt.Errorf("%w: %s is %s", ErrDecided, q.ID, q.Status)
		}
		q.Status = StatusMerged
		q.mergeToken = ""
		q.Revision = revision
		q.MergeNotes = notes
		q.Decided = d.now().UTC()
		return &txn{reason: "merged " + id, pin: id}, nil
	})
	if err != nil {
		return nil, err
	}
	d.logInfo(ctx, "dreamer: proposal merged", "scope", p.Scope.String(), "proposal", p.ID, "revision", revision)
	return st.byID(id), nil
}

// Changes returns the changeset that accepting p (or only its accepted ops
// at the indexes ops) would commit, and the revision it applies to: p.Base,
// or the collection's head when retention has removed the base (each change
// then carries the version from [Proposal.BaseBlobs] as its Base, and a note
// that no longer has it fails with an error wrapping [ErrStale]). It runs
// the same checks as [Dreamer.Accept].
func (d *Dreamer) Changes(ctx context.Context, p *Proposal, ops ...int) ([]memory.Change, string, error) {
	if p == nil {
		return nil, "", errf(ErrInvalidOption, "nil proposal")
	}
	if err := d.checkScope(p.Scope); err != nil {
		return nil, "", err
	}
	if err := checkOps(p, ops); err != nil {
		return nil, "", err
	}
	return d.prepare(ctx, p, ops)
}

// prepare checks p's accepted ops (all, or those at idx) against the
// guardrails on its base and returns the changes and the base revision.
func (d *Dreamer) prepare(ctx context.Context, p *Proposal, idx []int) ([]memory.Change, string, error) {
	tr, err := d.store.Checkout(ctx, p.Scope, p.Base, nil)
	gone := errors.Is(err, memory.ErrNotFound)
	if gone {
		tr, err = d.store.Checkout(ctx, p.Scope, "", nil)
	}
	if err != nil {
		return nil, "", fmt.Errorf("dreamer: checkout: %w", err)
	}
	base := tree{}
	for _, f := range tr.Files {
		base[f.Path] = string(f.Data)
	}
	sel := p.Accepted
	if len(idx) > 0 {
		sel = make([]Op, len(idx))
		for i, j := range idx {
			sel[i] = p.Accepted[j]
		}
	}
	c := newChecker(d.guards, base, nil, d.red, nil)
	c.trustRefs = true
	if raw, err := d.store.Collection(p.Scope).ReadFile(ctx, "", PolicyFile); err == nil {
		c.protect = append(c.protect, policyGlobs(string(raw))...)
	}
	if gone {
		// Maintenance removed the base: what the ops were made from is
		// known only by the versions stored with the proposal, and the
		// head must still have them.
		if err := checkBlobs(p, sel, tr.Files); err != nil {
			return nil, "", err
		}
	}
	ops := slices.Clone(sel)
	if err := c.run(ctx, ops); err != nil {
		return nil, "", err
	}
	c.finish()
	if len(c.rejected) > 0 {
		r := c.rejected[0]
		return nil, "", errf(ErrInvalidOption, "%s %s does not pass the guardrails: %s", r.Op.Kind, r.Op.Path, r.Reason)
	}
	ch := changes(base, c.cur)
	if gone {
		for i := range ch {
			v, ok := p.BaseBlobs[ch[i].Path]
			if !ok {
				return nil, "", errf(ErrStale, "%s: the base revision is gone and the version of %s it was made from is unknown", p.ID, ch[i].Path)
			}
			ch[i].Base = v
		}
	}
	return ch, tr.Revision, nil
}

// checkBlobs returns an error wrapping [ErrStale] when a note that ops
// touch is not, in head, the version the proposal recorded.
func checkBlobs(p *Proposal, ops []Op, head []memory.TreeFile) error {
	cur := make(map[string]string, len(head))
	for _, f := range head {
		cur[f.Path] = f.Blob
	}
	for i := range ops {
		for _, path := range touched(&ops[i]) {
			want, ok := p.BaseBlobs[path]
			if !ok {
				return errf(ErrStale, "%s: the base revision is gone and the version of %s it was made from is unknown", p.ID, path)
			}
			got, ok := cur[path]
			if !ok {
				got = memory.Absent
			}
			if got != want {
				return errf(ErrStale, "%s: %s changed since the proposal's base, which is gone", p.ID, path)
			}
		}
	}
	return nil
}

// baseBlobs records the versions in tr of the notes ops touch, and of the
// notes ch changes.
func baseBlobs(tr *memory.Tree, ops []Op, ch []memory.Change) map[string]string {
	cur := make(map[string]string, len(tr.Files))
	for _, f := range tr.Files {
		cur[f.Path] = f.Blob
	}
	out := map[string]string{}
	add := func(path string) {
		v, ok := cur[path]
		if !ok {
			v = memory.Absent
		}
		out[path] = v
	}
	for i := range ops {
		for _, path := range touched(&ops[i]) {
			add(path)
		}
	}
	for i := range ch {
		add(ch[i].Path)
	}
	return out
}

// Reject closes an open proposal without merging it and records the
// feedback, which later dreams see. A merging proposal is not open: finish
// it with Accept, which returns a merge that fails the guardrails again
// (and whose commit never landed) to open, so that it can be rejected. Of
// concurrent Accept and Reject calls,
// in any process, exactly one decides the proposal. It returns an error
// wrapping [ErrNotFound], [ErrDecided] or [ErrInvalidOption], or the
// store's error.
func (d *Dreamer) Reject(ctx context.Context, scope memory.Scope, id string, f Feedback) (*Proposal, error) {
	return d.review(ctx, scope, id, "reject", func(p *Proposal) error {
		if p.Status != StatusOpen {
			return fmt.Errorf("%w: %s is %s", ErrDecided, p.ID, p.Status)
		}
		if err := checkOps(p, f.Ops); err != nil {
			return err
		}
		d.addFeedback(p, VerdictReject, &f)
		p.Status = StatusRejected
		p.Decided = d.now().UTC()
		return nil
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
	return d.review(ctx, scope, id, "comment", func(p *Proposal) error {
		if err := checkOps(p, f.Ops); err != nil {
			return err
		}
		d.addFeedback(p, VerdictComment, &f)
		return nil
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
