package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Collection is one collection of a [Store]: read access to its history and
// maintenance. Get one with [Store.Collection]. A Collection is safe for
// concurrent use. Every method returns an error wrapping [ErrInvalidScope]
// when the collection's scope is invalid.
//
// Methods that take a revision accept "" for the current head.
type Collection struct {
	s     *Store
	scope Scope
}

// Scope returns the collection's scope.
func (c *Collection) Scope() Scope { return slices.Clone(c.scope) }

// Head returns the current revision, "" for an empty collection.
func (c *Collection) Head(ctx context.Context) (string, error) {
	if err := c.scope.Validate(); err != nil {
		return "", err
	}
	h, err := c.s.heads.Head(ctx, c.scope)
	if err != nil {
		return "", fmt.Errorf("memory: read head: %w", err)
	}
	return h, nil
}

func (c *Collection) resolve(ctx context.Context, rev string) (string, error) {
	if rev != "" {
		if err := c.scope.Validate(); err != nil {
			return "", err
		}
		return rev, nil
	}
	return c.Head(ctx)
}

// Revision returns one revision. A missing revision returns an error
// wrapping [ErrNotFound]. The result is the caller's to modify.
func (c *Collection) Revision(ctx context.Context, rev string) (*Revision, error) {
	rev, err := c.resolve(ctx, rev)
	if err != nil {
		return nil, err
	}
	if rev == "" {
		return nil, fmt.Errorf("%w: %s has no revisions", ErrNotFound, c.scope)
	}
	r, err := c.s.revision(ctx, c.scope, rev)
	if err != nil {
		return nil, err
	}
	return r.clone(), nil
}

// clone copies a revision deeply, so that callers cannot change the store's
// cache.
func (r *Revision) clone() *Revision {
	cp := *r
	cp.Changes = slices.Clone(r.Changes)
	if r.Merge != nil {
		m := *r.Merge
		m.Events = slices.Clone(r.Merge.Events)
		cp.Merge = &m
	}
	return &cp
}

// Snapshot returns the file list of a revision.
func (c *Collection) Snapshot(ctx context.Context, rev string) (*Snapshot, error) {
	rev, err := c.resolve(ctx, rev)
	if err != nil {
		return nil, err
	}
	_, files, err := c.s.state(ctx, c.scope, rev)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{Revision: rev, Files: make([]File, 0, len(files))}
	for _, f := range files {
		snap.Files = append(snap.Files, f)
	}
	slices.SortFunc(snap.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return snap, nil
}

// ReadFile returns the content of path at a revision. A missing path returns
// an error wrapping [ErrNotFound].
func (c *Collection) ReadFile(ctx context.Context, rev, path string) ([]byte, error) {
	rev, err := c.resolve(ctx, rev)
	if err != nil {
		return nil, err
	}
	_, files, err := c.s.state(ctx, c.scope, rev)
	if err != nil {
		return nil, err
	}
	f, ok := files[path]
	if !ok {
		return nil, fmt.Errorf("%w: %q in %s", ErrNotFound, path, c.scope)
	}
	return c.s.content(ctx, c.scope, f.Blob)
}

// Read returns the note at path at a revision, parsed with [ParseNote].
func (c *Collection) Read(ctx context.Context, rev, path string) (*Note, error) {
	data, err := c.ReadFile(ctx, rev, path)
	if err != nil {
		return nil, err
	}
	return ParseNote(path, data)
}

// Index builds the [Index] of a revision's Markdown notes.
func (c *Collection) Index(ctx context.Context, rev string) (*Index, error) {
	snap, err := c.Snapshot(ctx, rev)
	if err != nil {
		return nil, err
	}
	var files []rawFile
	for _, f := range snap.Files {
		if !isMarkdown(f.Path) {
			continue
		}
		data, err := c.s.content(ctx, c.scope, f.Blob)
		if err != nil {
			return nil, err
		}
		files = append(files, rawFile{f.Path, data})
	}
	return indexFiles(files), nil
}

// Conflicts returns the open conflict siblings at the head: the files whose
// name has the "stem~name" form the merge gives them.
func (c *Collection) Conflicts(ctx context.Context) ([]Note, error) {
	snap, err := c.Snapshot(ctx, "")
	if err != nil {
		return nil, err
	}
	var out []Note
	for _, f := range snap.Files {
		if siblingOf(f.Path) == "" {
			continue
		}
		data, err := c.s.content(ctx, c.scope, f.Blob)
		if err != nil {
			return nil, err
		}
		n, err := ParseNote(f.Path, data)
		if err != nil {
			n = &Note{Path: f.Path, Name: stem(f.Path), Body: string(data)}
		}
		if n.Conflict == "" {
			n.Conflict = siblingOf(f.Path)
		}
		out = append(out, *n)
	}
	return out, nil
}

// Log returns the revisions that changed path (every revision for ""),
// newest first, at most n of them (n <= 0: all). Errors wrap
// [ErrInvalidScope] or [ErrNotFound] (history removed by a concurrent
// [Collection.Maintain]), or come from the backend.
func (c *Collection) Log(ctx context.Context, path string, n int) ([]Revision, error) {
	r, err := c.Head(ctx)
	if err != nil {
		return nil, err
	}
	var out []Revision
	for r != "" && (n <= 0 || len(out) < n) {
		rev, err := c.s.revision(ctx, c.scope, r)
		if err != nil {
			return nil, err
		}
		if path == "" || slices.ContainsFunc(rev.Changes, func(ch ChangeRecord) bool { return ch.Path == path }) {
			out = append(out, *rev.clone())
		}
		r = rev.Parent
	}
	return out, nil
}

// FileDiff is one file that differs between two revisions.
type FileDiff struct {
	// Path is the file.
	Path string
	// Op is "add", "modify" or "delete".
	Op string
	// From and To are the content hashes ("" when absent).
	From, To string
}

// Diff lists the files that differ from revision a to revision b, sorted by
// path. Here "" means an empty collection, not the head. Errors wrap
// [ErrInvalidScope] or [ErrNotFound] (an unknown revision), or come from the
// backend.
func (c *Collection) Diff(ctx context.Context, a, b string) ([]FileDiff, error) {
	if err := c.scope.Validate(); err != nil {
		return nil, err
	}
	_, fa, err := c.s.state(ctx, c.scope, a)
	if err != nil {
		return nil, err
	}
	_, fb, err := c.s.state(ctx, c.scope, b)
	if err != nil {
		return nil, err
	}
	var out []FileDiff
	for p, f := range fb {
		o, ok := fa[p]
		switch {
		case !ok:
			out = append(out, FileDiff{Path: p, Op: "add", To: f.Blob})
		case o.Blob != f.Blob:
			out = append(out, FileDiff{Path: p, Op: "modify", From: o.Blob, To: f.Blob})
		}
	}
	for p, f := range fa {
		if _, ok := fb[p]; !ok {
			out = append(out, FileDiff{Path: p, Op: "delete", From: f.Blob})
		}
	}
	slices.SortFunc(out, func(x, y FileDiff) int { return strings.Compare(x.Path, y.Path) })
	return out, nil
}

// Revert commits path's content as of revision rev on top of the head: the
// file is restored, or deleted when it did not exist at rev. History is not
// rewritten. Errors wrap [ErrInvalidOption] (rev ""), [ErrNotFound] (an
// unknown revision), or are those of [Store.Commit].
func (c *Collection) Revert(ctx context.Context, rev, path string, m Meta) (*Result, error) {
	if rev == "" {
		return nil, fmt.Errorf("%w: revert needs a revision", ErrInvalidOption)
	}
	head, err := c.Head(ctx)
	if err != nil {
		return nil, err
	}
	ch := Change{Op: OpDelete, Path: path}
	data, err := c.ReadFile(ctx, rev, path)
	switch {
	case err == nil:
		ch = Change{Op: OpPut, Path: path, Data: data}
	case !errors.Is(err, ErrNotFound):
		return nil, err
	}
	if _, err := c.s.revision(ctx, c.scope, rev); err != nil {
		return nil, err
	}
	if m.Reason == "" {
		m.Reason = "revert " + path + " to " + rev
	}
	return c.s.Commit(ctx, c.scope, head, []Change{ch}, m)
}

// Retention says how much history [Collection.Maintain] keeps. A revision
// is kept when any set rule keeps it: it is among the KeepRevisions newest,
// or it is at most KeepDays old. With both zero, all history is kept. The
// head is always kept; Retention{KeepRevisions: 1} keeps no history.
type Retention struct {
	// KeepDays keeps revisions younger than this many days (0: unset).
	KeepDays int
	// KeepRevisions keeps this many newest revisions (0: unset).
	KeepRevisions int
	// Grace is how long unreferenced objects wait before deletion
	// (default [DefaultGrace]); a negative Grace deletes them at once,
	// which is only safe while nothing commits to the collection.
	Grace time.Duration
}

// DefaultGrace is the default [Retention.Grace].
const DefaultGrace = 7 * 24 * time.Hour

// MaintainReport describes what [Collection.Maintain] did.
type MaintainReport struct {
	// Head is the head after maintenance.
	Head string
	// Revisions is the number of revisions kept.
	Revisions int
	// Squashed is the number of revisions dropped from history.
	Squashed int
	// Deleted is the number of unreferenced objects deleted.
	Deleted int
	// Pending is the number of unreferenced objects waiting for their
	// grace period.
	Pending int
	// Collected is false when the backend cannot list content, so nothing
	// was garbage-collected.
	Collected bool
}

type gcState struct {
	At      time.Time `json:"at"`
	Pending []string  `json:"pending"`
}

// Maintain applies retention and collects garbage.
//
// Retention drops the revisions r keeps no more: the oldest kept revision
// becomes the root and the kept ones are rewritten onto it (their hashes
// change; their snapshots do not), then the head is swapped. A commit racing
// with it makes Maintain retry; sessions whose base was dropped keep working
// and merge against an empty base, so nothing is lost.
//
// Garbage collection needs a [BlobLister] backend. An object unreferenced by
// the history is deleted only when a previous Maintain, at least
// [Retention.Grace] earlier, also found it unreferenced (the pending list is
// stored in the collection), and when no commit has touched it within the
// last Grace: commits touch every object they write before they move the
// head, so content that comes back into use while Maintain runs is kept.
// This holds as long as each commit and each Maintain finishes within Grace.
//
// Errors wrap [ErrInvalidScope], [ErrInvalidOption] (negative retention),
// [ErrNotFound] or [ErrCorrupt] (damaged history), or [ErrHeadMoved] when
// commits kept moving the head through all of the store's retries; or they
// are ctx's error or come from the backend.
func (c *Collection) Maintain(ctx context.Context, r Retention) (*MaintainReport, error) {
	if err := c.scope.Validate(); err != nil {
		return nil, err
	}
	if r.KeepDays < 0 || r.KeepRevisions < 0 {
		return nil, fmt.Errorf("%w: negative retention", ErrInvalidOption)
	}
	if r.Grace == 0 {
		r.Grace = DefaultGrace
	}
	rep := &MaintainReport{}
	var chain []*Revision
	for attempt := 0; ; attempt++ {
		head, err := c.Head(ctx)
		if err != nil {
			return nil, err
		}
		chain, err = c.chain(ctx, head)
		if err != nil {
			return nil, err
		}
		cut := c.keep(chain, r)
		rep.Head, rep.Revisions, rep.Squashed = head, cut, len(chain)-cut
		if cut == len(chain) {
			break
		}
		parent := ""
		kept := make([]*Revision, cut)
		for j := cut - 1; j >= 0; j-- {
			nr := *chain[j]
			nr.Parent = parent
			data := encodeRevision(&nr)
			sm := hashOf(data)
			if err := c.s.put(ctx, c.scope, sm, data); err != nil {
				return nil, fmt.Errorf("memory: write revision: %w", err)
			}
			nr.Hash = hexOf(sm)
			parent = nr.Hash
			kept[j] = &nr
		}
		err = c.s.heads.Swap(ctx, c.scope, head, parent)
		if errors.Is(err, ErrHeadMoved) && attempt < c.s.retries {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("memory: swap head: %w", err)
		}
		rep.Head = parent
		chain = kept
		break
	}
	if c.s.lister == nil {
		return rep, nil
	}
	rep.Collected = true
	return rep, c.collect(ctx, chain, r, rep)
}

// keep returns how many of chain's newest revisions r keeps.
func (c *Collection) keep(chain []*Revision, r Retention) int {
	if r.KeepDays == 0 && r.KeepRevisions == 0 {
		return len(chain)
	}
	now := c.s.now()
	for i, rev := range chain {
		kept := i == 0 ||
			(r.KeepRevisions > 0 && i < r.KeepRevisions) ||
			(r.KeepDays > 0 && now.Sub(rev.At) <= time.Duration(r.KeepDays)*24*time.Hour)
		if !kept {
			return i
		}
	}
	return len(chain)
}

func (c *Collection) chain(ctx context.Context, head string) ([]*Revision, error) {
	var out []*Revision
	for r := head; r != ""; {
		rev, err := c.s.revision(ctx, c.scope, r)
		if err != nil {
			return nil, err
		}
		out = append(out, rev)
		r = rev.Parent
	}
	return out, nil
}

func (c *Collection) collect(ctx context.Context, chain []*Revision, r Retention, rep *MaintainReport) error {
	reach := map[string]bool{}
	for _, rev := range chain {
		reach[rev.Hash] = true
		reach[rev.Snapshot] = true
		files, err := c.s.snapshot(ctx, c.scope, rev.Snapshot)
		if err != nil {
			return err
		}
		for _, f := range files {
			reach[f.Blob] = true
		}
	}
	gcKey := gcScope(c.scope)
	stateRev, err := c.s.heads.Head(ctx, gcKey)
	if err != nil {
		return fmt.Errorf("memory: read maintenance state: %w", err)
	}
	var st gcState
	if stateRev != "" {
		reach[stateRev] = true
		data, err := c.s.object(ctx, c.scope, stateRev)
		if err == nil {
			_ = json.Unmarshal(data, &st)
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	now := c.s.now().UTC()
	if stateRev != "" && r.Grace > 0 && now.Sub(st.At) < r.Grace {
		rep.Pending = len(st.Pending)
		return nil
	}
	var unreachable []string
	for sm, err := range c.s.lister.List(ctx, c.scope) {
		if err != nil {
			return fmt.Errorf("memory: list blobs: %w", err)
		}
		if h := hexOf(sm); !reach[h] {
			unreachable = append(unreachable, h)
		}
	}
	pending := map[string]bool{}
	for _, h := range st.Pending {
		pending[h] = true
	}
	// Objects touched since the cutoff came back into use (or were just
	// written by a commit in flight): Delete keeps them.
	before := now.Add(-r.Grace)
	if r.Grace < 0 {
		before = now.Add(100 * 365 * 24 * time.Hour)
	}
	var left []string
	for _, h := range unreachable {
		if r.Grace < 0 || pending[h] {
			sm, _ := parseHash(h)
			deleted, err := c.s.lister.Delete(ctx, c.scope, sm, before)
			if err != nil {
				return fmt.Errorf("memory: delete blob: %w", err)
			}
			if deleted {
				rep.Deleted++
				continue
			}
		}
		left = append(left, h)
	}
	rep.Pending = len(left)
	data, _ := json.Marshal(gcState{At: now, Pending: append([]string{}, left...)}) //nolint:errchkjson // plain struct
	sm := hashOf(data)
	if err := c.s.put(ctx, c.scope, sm, data); err != nil {
		return fmt.Errorf("memory: write maintenance state: %w", err)
	}
	if err := c.s.heads.Swap(ctx, gcKey, stateRev, hexOf(sm)); err != nil && !errors.Is(err, ErrHeadMoved) {
		return fmt.Errorf("memory: write maintenance state: %w", err)
	}
	return nil
}
