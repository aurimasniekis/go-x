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
//     with a fresh token, in one commit. Two writers that start from the same
//     state therefore always conflict on it: the store keeps the first and
//     writes the second as a conflict sibling, which tells the second writer
//     that it lost. The loser removes what its commit left behind and runs
//     its change again on the new state, so every check (one open proposal,
//     a proposal still open when it is accepted or rejected) holds across
//     Dreamer values and processes.
//   - <dir>/proposals/<id>.json holds a proposal's body: what the dream
//     produced. It is written once, in the commit that adds the proposal to
//     state.json, and a body that state.json does not list is ignored.

// stateRetries is how often a state change is retried after losing to a
// concurrent writer.
const stateRetries = 8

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
	Revision   string           `json:"revision,omitempty"`
	Siblings   []string         `json:"siblings,omitempty"`
	MergeNotes []string         `json:"merge_notes,omitempty"`
	Feedback   []FeedbackRecord `json:"feedback,omitempty"`
	FbDropped  int              `json:"feedback_dropped,omitempty"`
}

func recordOf(p *Proposal) record {
	return record{
		ID: p.ID, Created: p.Created, Status: p.Status, Decided: p.Decided, MergeOps: p.MergeOps,
		Revision: p.Revision, Siblings: p.Siblings, MergeNotes: p.MergeNotes, Feedback: p.Feedback,
		FbDropped: p.FeedbackDropped,
	}
}

func (r *record) applyTo(p *Proposal) {
	p.ID, p.Created, p.Status, p.Decided, p.MergeOps = r.ID, r.Created, r.Status, r.Decided, r.MergeOps
	p.Revision, p.Siblings, p.MergeNotes, p.Feedback = r.Revision, r.Siblings, r.MergeNotes, r.Feedback
	p.FeedbackDropped = r.FbDropped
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

// lostRace reports whether a state commit lost to a concurrent writer: its
// state file was written as a conflict sibling.
func lostRace(dir string, res *memory.Result) bool {
	return slices.ContainsFunc(res.Siblings, func(s string) bool { return strings.HasPrefix(s, dir+"/state~") })
}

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
// one state commit. When the commit loses to a concurrent writer, update
// removes what it left behind and runs fn again on the new state. fn
// returning a nil txn writes nothing. update returns the state as
// committed.
func (d *Dreamer) update(ctx context.Context, scope memory.Scope, fn func(st *state) (*txn, error)) (*state, error) {
	var junk []string // siblings and bodies of lost commits
	for range stateRetries {
		st, err := d.loadState(ctx, scope)
		if err != nil {
			return nil, d.clean(ctx, junk, err)
		}
		tx, err := fn(st)
		if err != nil || tx == nil {
			return st, d.clean(ctx, junk, err)
		}
		ch, err := d.stateChanges(st, tx)
		if err != nil {
			return nil, d.clean(ctx, junk, err)
		}
		writes := map[string]bool{}
		for _, c := range ch {
			writes[c.Path] = true
		}
		for _, j := range junk {
			if st.files[j] && !writes[j] {
				ch = append(ch, memory.Change{Op: memory.OpDelete, Path: j})
			}
		}
		res, err := d.store.Commit(ctx, d.state, st.rev, ch, memory.Meta{Author: d.author, Reason: tx.reason, Session: "dreamer"})
		if err != nil {
			return nil, d.clean(ctx, junk, fmt.Errorf("dreamer: state: %w", err))
		}
		if !lostRace(st.dir, res) {
			st.rev = res.Revision
			return st, nil
		}
		junk = append(junk, res.Siblings...)
		for _, p := range tx.add {
			junk = append(junk, proposalPath(st.dir, p.ID))
		}
	}
	return nil, d.clean(ctx, junk, fmt.Errorf("dreamer: state of %s: %w: lost to concurrent writers %d times", scope, memory.ErrBusy, stateRetries))
}

// clean removes what lost state commits left behind (their conflict
// siblings, and bodies that the state does not list) and returns err. It is
// best effort: leftovers are ignored by loadState.
func (d *Dreamer) clean(ctx context.Context, junk []string, err error) error {
	if len(junk) == 0 {
		return err
	}
	col := d.store.Collection(d.state)
	snap, serr := col.Snapshot(ctx, "")
	if serr != nil {
		return err
	}
	have := map[string]bool{}
	for _, f := range snap.Files {
		have[f.Path] = true
	}
	listed := map[string]bool{}
	for _, j := range junk {
		dir, _, _ := strings.Cut(j, "/")
		if listed[dir] || !have[statePath(dir)] {
			continue
		}
		listed[dir] = true
		if data, rerr := col.ReadFile(ctx, snap.Revision, statePath(dir)); rerr == nil {
			var sf stateFile
			if json.Unmarshal(data, &sf) == nil {
				for i := range sf.Proposals {
					listed[proposalPath(dir, sf.Proposals[i].ID)] = true
				}
			}
		}
	}
	var ch []memory.Change
	for _, j := range junk {
		if have[j] && !listed[j] {
			ch = append(ch, memory.Change{Op: memory.OpDelete, Path: j})
			have[j] = false
		}
	}
	if len(ch) > 0 {
		_, _ = d.store.Commit(context.WithoutCancel(ctx), d.state, snap.Revision, ch,
			memory.Meta{Author: d.author, Reason: "remove leftovers of a lost state commit", Session: "dreamer"})
	}
	return err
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
		// Base Absent: a body is always (re)created, also when a lost
		// commit wrote it and a cleanup removed it since.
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

// Accept merges an open proposal into its collection, the same three-way
// merge as any session commit, and records the feedback. With f.Ops, only
// those accepted ops are merged, applied in order to the proposal's base.
//
// Before merging, Accept checks the stored ops against the guardrails
// again (the current [Guards], the base's and the head's [PolicyFile], and
// the index check for a partial accept), so a proposal edited in the state
// collection cannot write protected notes; it does not check citations
// again, nor call the [Reviewer]. An op that fails, or that needs an op left
// out, fails Accept with [ErrInvalidOption].
//
// Accept first marks the proposal [StatusMerging], which only one of
// several concurrent Accept and Reject calls (in any process) can do, then
// commits the changes and marks it merged. The merge commit is idempotent:
// when Accept fails after the mark, the proposal stays merging and Accept
// can be called again to finish.
//
// It returns the updated proposal, or an error wrapping [ErrNotFound],
// [ErrDecided] (not open or merging), [ErrInvalidOption], or the store's
// error.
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
			if rerr := d.reopen(ctx, scope, id); rerr != nil {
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
			return d.markMerged(ctx, scope, p, rev, nil, nil)
		}
	default:
		return nil, fmt.Errorf("%w: %s is %s", ErrDecided, p.ID, p.Status)
	}
	ch, base, err := d.prepare(ctx, p, ops)
	if err != nil {
		if p.Status == StatusMerging {
			// The merge never landed and the guardrails no longer allow it:
			// give the proposal back to review, so that it can be closed.
			if rerr := d.reopen(ctx, scope, id); rerr != nil {
				return nil, errors.Join(err, rerr)
			}
			err = fmt.Errorf("%w (the proposal is open again)", err)
		}
		return nil, err
	}
	if p.Status == StatusOpen {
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
	if err != nil {
		return nil, fmt.Errorf("dreamer: merge (the proposal stays merging; accept again to finish): %w", err)
	}
	return d.markMerged(ctx, scope, p, res.Revision, res.Siblings, res.Notes)
}

// reopen returns a merging proposal to open, with the decision time cleared.
// The feedback recorded by the Accept stays.
func (d *Dreamer) reopen(ctx context.Context, scope memory.Scope, id string) error {
	_, err := d.update(ctx, scope, func(st *state) (*txn, error) {
		q := st.byID(id)
		if q == nil || q.Status != StatusMerging {
			return nil, nil //nolint:nilnil // a nil txn writes nothing: someone else decided
		}
		q.Status = StatusOpen
		q.MergeOps = nil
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
func (d *Dreamer) markMerged(ctx context.Context, scope memory.Scope, p *Proposal, revision string, siblings, notes []string) (*Proposal, error) {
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
		q.Revision = revision
		q.Siblings = siblings
		q.MergeNotes = notes
		q.Decided = d.now().UTC()
		return &txn{reason: "merged " + id, pin: id}, nil
	})
	if err != nil {
		return nil, err
	}
	d.logInfo(ctx, "dreamer: proposal merged", "scope", p.Scope.String(), "proposal", p.ID, "revision", revision,
		"siblings", len(siblings))
	return st.byID(id), nil
}

// Changes returns the changeset that accepting p (or only its accepted ops
// at the indexes ops) would commit, and the revision it applies to: p.Base,
// or the collection's head when retention has removed the base. It runs the
// same checks as [Dreamer.Accept].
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
	if errors.Is(err, memory.ErrNotFound) {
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
	ops := slices.Clone(sel)
	if err := c.run(ctx, ops); err != nil {
		return nil, "", err
	}
	c.finish()
	if len(c.rejected) > 0 {
		r := c.rejected[0]
		return nil, "", errf(ErrInvalidOption, "%s %s does not pass the guardrails: %s", r.Op.Kind, r.Op.Path, r.Reason)
	}
	return changes(base, c.cur), tr.Revision, nil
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
