package memory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory/internal/diff3"
	"github.com/aurimasniekis/go-x/redact"
)

// ChangeOp is the kind of a [Change].
type ChangeOp string

// Change operations.
const (
	// OpPut creates or replaces a file.
	OpPut ChangeOp = "put"
	// OpDelete removes a file.
	OpDelete ChangeOp = "delete"
)

// Absent is the [Change.Base] value saying the change was made from a path
// that did not exist.
const Absent = "-"

// Change is one file change in a commit.
type Change struct {
	// Op is OpPut or OpDelete.
	Op ChangeOp `json:"op"`
	// Path is the file's path in the collection.
	Path string `json:"path"`
	// Data is the new content, for OpPut.
	Data []byte `json:"data,omitempty"`
	// Base optionally names the content this change was made from, when it
	// is not the content at the commit's base revision: the hex SHA-256 of
	// that content, or [Absent]. Sessions use it for files that changed on
	// disk while a commit was in flight. "" means the base revision's
	// content.
	Base string `json:"base,omitempty"`
}

// Meta describes a commit.
type Meta struct {
	// Key makes the commit idempotent: a commit whose key is already in the
	// history since its base returns the earlier result instead of applying
	// the changes again. Empty means no idempotency.
	Key string `json:"key,omitempty"`
	// Session names the writer; conflict siblings are named after it.
	Session string `json:"session,omitempty"`
	// Author and Reason are recorded in the revision.
	Author string `json:"author,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Policy allows changes below [PolicyDir].
	Policy bool `json:"policy,omitempty"`
}

// Result is the outcome of a commit.
type Result struct {
	// Revision is the new head, or the unchanged head when the commit
	// changed nothing.
	Revision string `json:"revision"`
	// Merged is true when the head had moved past the commit's base and the
	// changes were merged onto it. It is always false with [WithRejectStale]:
	// nothing is merged there, a commit onto a moved head is only checked
	// (the revision still records the head it was made onto).
	Merged bool `json:"merged,omitempty"`
	// Replayed is true when the commit's key was found in the history: the
	// earlier commit's result is returned and nothing new was written.
	Replayed bool `json:"replayed,omitempty"`
	// Siblings are the conflict siblings the merge wrote.
	//
	// Merging and conflict siblings are being phased out in favor of
	// [WithRejectStale], where a conflicting commit fails with [ErrConflict]
	// and this is always empty. (Not marked deprecated for tooling yet, so
	// that dependents can migrate first.)
	Siblings []string `json:"siblings,omitempty"`
	// Notes are human-readable remarks: ignored changes, edit-beats-delete
	// decisions, a missing base.
	Notes []string `json:"notes,omitempty"`
	// Events are the recorded merge decisions.
	Events []MergeEvent `json:"events,omitempty"`
}

// SecretPolicy says what a commit does with content the secret scan flags.
type SecretPolicy int

// Secret policies.
const (
	// SecretReject fails the commit with [ErrSecret] (the default).
	SecretReject SecretPolicy = iota
	// SecretMask replaces the secret with the redactor's mask and commits.
	SecretMask
	// SecretAllow commits the content unchanged.
	SecretAllow
)

// DefaultRetries is the default number of times a commit merges again after
// losing the compare-and-swap race.
const DefaultRetries = 16

// Store is a memory store over a [Blobs] and a [Heads] backend: any number of
// collections, each with one linear history. Create it with [New].
//
// A Store is safe for concurrent use, and any number of Stores in any number
// of processes may share a backend: commits are serialized only by the
// head's compare-and-swap.
type Store struct {
	blobs   Blobs
	heads   Heads
	lister  BlobLister
	limits  Limits
	red     *redact.Redactor
	secrets SecretPolicy
	now     func() time.Time
	log     *slog.Logger
	observe func(Scope, *Result)
	forbid  []string
	exts    []string
	retries int
	stored  bool
	reject  bool
	render  RenderOptions

	cacheMu sync.Mutex
	cache   map[string]any
}

// Option configures [New].
type Option func(*Store)

// WithLimits sets the size limits; zero fields keep their defaults.
func WithLimits(l Limits) Option { return func(s *Store) { s.limits = l.withDefaults() } }

// WithRedactor sets the secret scanner (default redact.New(): the redact
// module's default token prefixes and patterns). Secrets registered with
// [redact.Redactor.Add] are found too.
func WithRedactor(r *redact.Redactor) Option { return func(s *Store) { s.red = r } }

// WithSecretPolicy sets what a commit does when the scan finds a secret
// (default [SecretReject]).
func WithSecretPolicy(p SecretPolicy) Option { return func(s *Store) { s.secrets = p } }

// WithClock sets the time source for revision times and maintenance (default
// time.Now).
func WithClock(now func() time.Time) Option { return func(s *Store) { s.now = now } }

// WithLogger sets a logger for commit retries and merges (default: none).
// Note content is never logged.
func WithLogger(l *slog.Logger) Option { return func(s *Store) { s.log = l } }

// WithObserver sets a function called after every commit that moved a head,
// for example to publish a change feed. It runs on the committing goroutine
// and must not block.
func WithObserver(fn func(scope Scope, r *Result)) Option { return func(s *Store) { s.observe = fn } }

// WithForbidden adds path patterns commits may not touch, in [path.Match]
// syntax against the whole path; a pattern ending in "/" forbids everything
// below matching directories.
func WithForbidden(patterns ...string) Option {
	return func(s *Store) { s.forbid = append(s.forbid, patterns...) }
}

// WithExtensions sets the allowed file extensions, such as ".md" (default
// .md, .txt, .json, .yaml and .yml). No arguments allows every extension.
func WithExtensions(exts ...string) Option {
	return func(s *Store) {
		s.exts = make([]string, len(exts))
		for i, e := range exts {
			s.exts[i] = strings.ToLower(e)
		}
	}
}

// WithRejectStale makes the store reject stale writes like a rejected git
// push, instead of merging them.
//
// With it, [Store.Commit] checks every change against the version of its
// file the writer saw (the file in the base revision, or [Change.Base]).
// A commit that changes a file that has changed since fails as a whole with
// an error wrapping [ErrConflict], a [*ConflictError] carrying the head and
// the current versions. Nothing is merged, no conflict sibling is written and
// nothing is lost: re-read, redo the change and commit again ([Session]
// has [Session.ReadHead] and [Session.Resolve] for that). Creating a file
// that exists conflicts too. Without the option, concurrent edits are merged
// and overlapping ones become conflict siblings.
//
// Merging and conflict siblings are deprecated: a later release will remove
// them and make rejection the only mode.
func WithRejectStale() Option { return func(s *Store) { s.reject = true } }

// WithRetries sets how many times a commit merges again after losing the
// compare-and-swap race before it fails with [ErrBusy] (default
// [DefaultRetries]).
func WithRetries(n int) Option { return func(s *Store) { s.retries = n } }

// WithStoredIndex makes every commit store a generated [IndexFile] at the
// collection root, rendered with o. By default the index is generated for
// sessions only and never stored. Either way commits cannot write it.
func WithStoredIndex(o RenderOptions) Option {
	return func(s *Store) {
		s.stored = true
		s.render = o
	}
}

// WithIndexOptions sets how sessions render the generated [IndexFile]
// (default zero [RenderOptions]).
func WithIndexOptions(o RenderOptions) Option { return func(s *Store) { s.render = o } }

// New returns a Store over blobs and heads. When blobs also implements
// [BlobLister], [Collection.Maintain] garbage-collects unreferenced content.
// It returns an error wrapping [ErrInvalidOption] for a nil backend or an
// invalid option value.
func New(blobs Blobs, heads Heads, opts ...Option) (*Store, error) {
	s := &Store{
		blobs: blobs, heads: heads,
		limits:  Limits{}.withDefaults(),
		secrets: SecretReject,
		now:     time.Now,
		exts:    []string{".md", ".txt", ".json", ".yaml", ".yml"},
		retries: DefaultRetries,
		cache:   map[string]any{},
	}
	for _, o := range opts {
		o(s)
	}
	switch {
	case blobs == nil || heads == nil:
		return nil, fmt.Errorf("%w: nil backend", ErrInvalidOption)
	case s.now == nil:
		return nil, fmt.Errorf("%w: nil clock", ErrInvalidOption)
	case s.retries < 0:
		return nil, fmt.Errorf("%w: negative retries", ErrInvalidOption)
	case s.secrets < SecretReject || s.secrets > SecretAllow:
		return nil, fmt.Errorf("%w: secret policy %d", ErrInvalidOption, s.secrets)
	}
	for _, p := range s.forbid {
		if _, err := path.Match(strings.TrimSuffix(p, "/"), ""); err != nil {
			return nil, fmt.Errorf("%w: pattern %q", ErrInvalidOption, p)
		}
	}
	if s.red == nil {
		s.red = redact.New()
	}
	s.lister, _ = blobs.(BlobLister)
	return s, nil
}

// Collection returns the collection at scope. The scope is validated by the
// collection's methods.
func (s *Store) Collection(scope Scope) *Collection {
	return &Collection{s: s, scope: slices.Clone(scope)}
}

type prepared struct {
	op   ChangeOp
	path string
	data []byte
	sum  sum
	base string
}

// prepare validates changes and scans them and the commit's metadata for
// secrets; with [SecretMask] the returned Meta is masked.
func (s *Store) prepare(changes []Change, m Meta) ([]prepared, *Result, Meta, error) {
	m, err := s.scanMeta(m)
	if err != nil {
		return nil, nil, m, err
	}
	out, res, err := s.prepareChanges(changes, m)
	return out, res, m, err
}

func (s *Store) prepareChanges(changes []Change, m Meta) ([]prepared, *Result, error) {
	res := &Result{}
	seen := map[string]bool{}
	var out []prepared
	var total int64
	for i := range changes {
		c := &changes[i]
		if seen[c.Path] {
			return nil, nil, fmt.Errorf("%w: path %q changed twice", ErrInvalidOption, c.Path)
		}
		seen[c.Path] = true
		if path.Base(c.Path) == IndexFile {
			res.Notes = append(res.Notes, "ignored "+c.Path+": the index is generated")
			res.Events = append(res.Events, MergeEvent{Path: c.Path, Kind: MergeIgnored})
			continue
		}
		if err := s.checkPath(c.Path, m.Policy); err != nil {
			return nil, nil, err
		}
		if err := s.scanPath(i, c.Path); err != nil {
			return nil, nil, err
		}
		if c.Base != "" && c.Base != Absent {
			if _, err := parseHash(c.Base); err != nil {
				return nil, nil, fmt.Errorf("%w: change base for %q", ErrInvalidOption, c.Path)
			}
		}
		p := prepared{op: c.Op, path: c.Path, base: c.Base}
		switch c.Op {
		case OpDelete:
		case OpPut:
			data := c.Data
			if int64(len(data)) > s.limits.NoteBytes && s.limits.NoteBytes >= 0 {
				return nil, nil, fmt.Errorf("%w: %q is %d bytes, limit %d", ErrTooLarge, c.Path, len(data), s.limits.NoteBytes)
			}
			if err := checkContent(c.Path, data); err != nil {
				return nil, nil, err
			}
			data, err := s.scan(c.Path, data)
			if err != nil {
				return nil, nil, err
			}
			total += int64(len(data))
			p.data = data
			p.sum = hashOf(data)
		default:
			return nil, nil, fmt.Errorf("%w: change op %q", ErrInvalidOption, c.Op)
		}
		out = append(out, p)
	}
	if total > s.limits.CommitBytes && s.limits.CommitBytes >= 0 {
		return nil, nil, fmt.Errorf("%w: commit writes %d bytes, limit %d", ErrTooLarge, total, s.limits.CommitBytes)
	}
	return out, res, nil
}

// scanPath refuses a path the secret scan flags, under every policy but
// [SecretAllow]: a path cannot be masked. The error names the change by
// index, never the path.
func (s *Store) scanPath(i int, p string) error {
	if s.secrets == SecretAllow || s.red.Text(p) == p {
		return nil
	}
	return fmt.Errorf("%w: the path of change %d", ErrSecret, i)
}

// scanMeta applies the secret policy to the commit's metadata strings.
func (s *Store) scanMeta(m Meta) (Meta, error) {
	if s.secrets == SecretAllow {
		return m, nil
	}
	for _, f := range []struct {
		name string
		v    *string
	}{{"Key", &m.Key}, {"Session", &m.Session}, {"Author", &m.Author}, {"Reason", &m.Reason}} {
		masked := s.red.Text(*f.v)
		if masked == *f.v {
			continue
		}
		if s.secrets == SecretReject {
			return m, fmt.Errorf("%w: commit metadata field %s", ErrSecret, f.name)
		}
		*f.v = masked
	}
	return m, nil
}

// scan applies the secret policy to data.
func (s *Store) scan(p string, data []byte) ([]byte, error) {
	if s.secrets == SecretAllow {
		return data, nil
	}
	text := string(data)
	masked := s.red.Text(text)
	if masked == text {
		return data, nil
	}
	if s.secrets == SecretMask {
		return []byte(masked), nil
	}
	line := 1
	for i := range min(len(text), len(masked)) {
		if text[i] != masked[i] {
			break
		}
		if text[i] == '\n' {
			line++
		}
	}
	return nil, fmt.Errorf("%w: %q line %d", ErrSecret, p, line)
}

// Commit applies changes to the collection at scope. With [WithRejectStale]
// a commit that changes a file that changed since it was read is rejected
// with [ErrConflict] instead of being merged (see that option); the rest of
// this comment describes the default, deprecated mode. base is the revision
// the changes were made from ("" for an empty collection). When the head has
// moved past base, the changes are merged onto it file by file (see the
// package documentation for the rules) and the result is committed with a
// compare-and-swap, merging again when another commit won the race.
//
// Commits fail only on validation, never on content conflicts (unless
// [WithRejectStale] is set). Validation:
//
//   - paths are clean, relative, UTF-8 without control, combining or format
//     characters, at most [Limits.Depth] directories deep, with an allowed
//     extension ([WithExtensions]) and not matching [WithForbidden];
//   - hidden files, version control data and harness configuration (.git*,
//     .claude, .codex, .agents, .mcp.json) are refused, and [PolicyDir] needs
//     [Meta.Policy];
//   - new paths may not use the conflict sibling form "stem~name.ext";
//   - content is UTF-8 text without NUL bytes, within the [Limits], and
//     passes the secret scan ([WithSecretPolicy]), as do the paths and the
//     Meta strings (a flagged path is refused even under [SecretMask]);
//   - changes to [IndexFile] are ignored and reported in Result.Notes.
//
// The collection-wide limits ([Limits.Files], [Limits.CollectionBytes]) only
// refuse commits that grow a collection that is over them, so deletions
// always go through.
//
// Losing the race to another commit makes Commit wait a random time (up to
// 2ms after the first loss, doubling up to 512ms, or up to twice the time
// an attempt took when that is longer, at most 2s) and merge again, at most
// [WithRetries] times.
//
// Errors wrap [ErrConflict] (with [WithRejectStale]), [ErrInvalidScope], [ErrForbiddenPath], [ErrInvalidContent],
// [ErrTooLarge], [ErrSecret], [ErrInvalidOption] or [ErrBusy], are ctx's
// error, or come from the backend. A commit that changes nothing returns the
// current head.
func (s *Store) Commit(ctx context.Context, scope Scope, base string, changes []Change, m Meta) (*Result, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if base != "" {
		if _, err := parseHash(base); err != nil {
			return nil, fmt.Errorf("%w: base revision %q", ErrNotFound, base)
		}
	}
	prep, res, m, err := s.prepare(changes, m)
	if err != nil {
		return nil, err
	}
	if len(prep) == 0 {
		head, err := s.heads.Head(ctx, scope)
		if err != nil {
			return nil, fmt.Errorf("memory: read head: %w", err)
		}
		res.Revision = head
		return res, nil
	}
	for i := range prep {
		if prep[i].op == OpPut {
			if err := s.put(ctx, scope, prep[i].sum, prep[i].data); err != nil {
				return nil, fmt.Errorf("memory: write blob: %w", err)
			}
		}
	}
	run := &commitRun{memo: map[string]memoEntry{}, budget: diff3.NewBudget(s.mergeSteps())}
	baseFiles, err := s.filesAt(ctx, scope, base)
	if errors.Is(err, ErrNotFound) {
		run.baseGone = true
		what := "merged against"
		if s.reject {
			what = "checked against"
		}
		res.Notes = append(res.Notes, "base revision not found (removed by maintenance): "+what+" an empty base")
		baseFiles = map[string]File{}
	} else if err != nil {
		return nil, err
	}
	var took time.Duration
	for attempt := 0; attempt <= s.retries; attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, retryDelay(attempt, took)); err != nil {
				return nil, err
			}
		}
		start := time.Now()
		r, err := s.tryCommit(ctx, scope, base, baseFiles, prep, m, res, run)
		took = time.Since(start)
		if errors.Is(err, ErrHeadMoved) {
			if s.log != nil {
				s.log.DebugContext(ctx, "memory: head moved, merging again", "scope", scope.String(), "attempt", attempt+1)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		return r, nil
	}
	return nil, fmt.Errorf("%w: %s after %d attempts", ErrBusy, scope, s.retries+1)
}

// mergeSteps is the diff work budget of one commit.
func (s *Store) mergeSteps() int {
	if s.limits.MergeSteps < 0 {
		return math.MaxInt
	}
	return s.limits.MergeSteps
}

// retryDelay is the wait before retry attempt n (1-based): a random time up
// to a window that doubles from 2ms to 512ms, or twice the last attempt's
// duration when that is longer (at most 2s), so that slow backends spread
// their contenders out as much as fast ones ("full jitter").
func retryDelay(n int, took time.Duration) time.Duration {
	window := int64(2*time.Millisecond) << min(n-1, 8)
	window = min(max(window, 2*int64(took)), int64(2*time.Second))
	return time.Duration(rand.Int64N(window) + 1) //nolint:gosec // G404: jitter, not security
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("memory: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

// put stores an object and, on a backend that can delete, touches it: the
// write barrier that keeps a concurrent [Collection.Maintain] from deleting
// it before the head references it (see [BlobLister]). A Touch that finds
// the object gone puts it again.
func (s *Store) put(ctx context.Context, scope Scope, sm sum, data []byte) error {
	for range 4 {
		if err := s.blobs.Put(ctx, scope, sm, data); err != nil {
			return err
		}
		if s.lister == nil {
			return nil
		}
		err := s.lister.Touch(ctx, scope, sm, s.now())
		if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return fmt.Errorf("%w: blob %s keeps disappearing", ErrBusy, hexOf(sm))
}

func (s *Store) tryCommit(ctx context.Context, scope Scope, base string, baseFiles map[string]File, prep []prepared, m Meta, pre *Result, run *commitRun) (*Result, error) {
	head, err := s.heads.Head(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("memory: read head: %w", err)
	}
	if m.Key != "" {
		if prev, err := s.findKey(ctx, scope, head, base, m.Key); err != nil {
			return nil, err
		} else if prev != nil {
			r := &Result{Revision: prev.Hash, Replayed: true, Notes: slices.Clone(pre.Notes)}
			if prev.Merge != nil {
				r.Merged = !s.reject
				r.Events = slices.Clone(prev.Merge.Events)
				for _, e := range prev.Merge.Events {
					if e.Kind == MergeSibling {
						r.Siblings = append(r.Siblings, e.Sibling)
					}
				}
			}
			return r, nil
		}
	}
	headRev, headFiles, err := s.state(ctx, scope, head)
	if err != nil {
		return nil, err
	}
	var mr *mergeResult
	if s.reject {
		files0, err := s.apply(baseFiles, run.baseGone, headFiles, head, prep)
		if err != nil {
			return nil, err
		}
		mr = &mergeResult{files: files0, blobs: map[sum][]byte{}, used: map[sum]struct{}{}}
	} else if mr, err = s.merge(ctx, scope, baseFiles, headFiles, prep, m, run); err != nil {
		return nil, err
	}
	if s.stored {
		if err := s.storeIndex(ctx, scope, mr); err != nil {
			return nil, err
		}
	}
	files := slices.SortedFunc(maps.Values(mr.files), func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	var total, headTotal int64
	for _, f := range files {
		total += f.Size
	}
	for _, f := range headFiles {
		headTotal += f.Size
	}
	// Only growth is refused, so that a collection over a (lowered) limit
	// can still be cleaned up.
	if len(files) > s.limits.Files && s.limits.Files >= 0 && len(files) > len(headFiles) {
		return nil, fmt.Errorf("%w: collection would have %d files, limit %d", ErrTooLarge, len(files), s.limits.Files)
	}
	if total > s.limits.CollectionBytes && s.limits.CollectionBytes >= 0 && total > headTotal {
		return nil, fmt.Errorf("%w: collection would be %d bytes, limit %d", ErrTooLarge, total, s.limits.CollectionBytes)
	}
	res := &Result{
		Merged: head != base && !s.reject, Notes: append(slices.Clone(pre.Notes), mr.notes...), Siblings: mr.siblings,
		Events: append(slices.Clone(pre.Events), mr.events...),
	}
	snap := encodeSnapshot(files)
	snapSum := hashOf(snap)
	if headRev != nil && headRev.Snapshot == hexOf(snapSum) {
		res.Revision = head
		res.Merged = false
		return res, nil
	}
	for sm, data := range mr.blobs {
		if err := s.put(ctx, scope, sm, data); err != nil {
			return nil, fmt.Errorf("memory: write blob: %w", err)
		}
	}
	if err := s.put(ctx, scope, snapSum, snap); err != nil {
		return nil, fmt.Errorf("memory: write snapshot: %w", err)
	}
	rev := &Revision{
		Parent: head, Snapshot: hexOf(snapSum), Base: base, Key: m.Key,
		Session: m.Session, Author: m.Author, Reason: m.Reason,
		At:      s.now().UTC(),
		Changes: diffFiles(headFiles, mr.files),
	}
	if head != base {
		rev.Merge = &MergeRecord{Onto: head, Events: res.Events}
	}
	data := encodeRevision(rev)
	revSum := hashOf(data)
	if err := s.put(ctx, scope, revSum, data); err != nil {
		return nil, fmt.Errorf("memory: write revision: %w", err)
	}
	rev.Hash = hexOf(revSum)
	if err := s.heads.Swap(ctx, scope, head, rev.Hash); err != nil {
		if errors.Is(err, ErrHeadMoved) {
			return nil, err
		}
		return nil, fmt.Errorf("memory: swap head: %w", err)
	}
	s.cachePut(scope, "r:"+rev.Hash, rev)
	res.Revision = rev.Hash
	if s.observe != nil {
		s.observe(slices.Clone(scope), res)
	}
	return res, nil
}

func diffFiles(old, cur map[string]File) []ChangeRecord {
	var out []ChangeRecord
	for p, f := range cur {
		if o, ok := old[p]; !ok || o.Blob != f.Blob {
			out = append(out, ChangeRecord{Op: string(OpPut), Path: p})
		}
	}
	for p := range old {
		if _, ok := cur[p]; !ok {
			out = append(out, ChangeRecord{Op: string(OpDelete), Path: p})
		}
	}
	slices.SortFunc(out, func(a, b ChangeRecord) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// findKey looks for a revision with key between head and base.
func (s *Store) findKey(ctx context.Context, scope Scope, head, base, key string) (*Revision, error) {
	r := head
	for i := 0; r != "" && r != base && i < 1000; i++ {
		rev, err := s.revision(ctx, scope, r)
		if errors.Is(err, ErrNotFound) {
			return nil, nil //nolint:nilnil // history ends here: no earlier commit
		}
		if err != nil {
			return nil, err
		}
		if rev.Key == key {
			return rev, nil
		}
		r = rev.Parent
	}
	return nil, nil //nolint:nilnil // not found
}

func (s *Store) cacheGet(scope Scope, k string) (any, bool) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	v, ok := s.cache[scope.String()+"\x00"+k]
	return v, ok
}

func (s *Store) cachePut(scope Scope, k string, v any) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if len(s.cache) >= 4096 {
		clear(s.cache)
	}
	s.cache[scope.String()+"\x00"+k] = v
}

// object reads a stored object by hex hash.
func (s *Store) object(ctx context.Context, scope Scope, h string) ([]byte, error) {
	sm, err := parseHash(h)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, h)
	}
	data, err := s.blobs.Get(ctx, scope, sm)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrCorrupt) {
			return nil, err
		}
		return nil, fmt.Errorf("memory: read %s: %w", h, err)
	}
	return data, nil
}

func (s *Store) revision(ctx context.Context, scope Scope, h string) (*Revision, error) {
	if v, ok := s.cacheGet(scope, "r:"+h); ok {
		r, _ := v.(*Revision)
		return r, nil
	}
	data, err := s.object(ctx, scope, h)
	if err != nil {
		return nil, err
	}
	r, err := decodeRevision(h, data)
	if err != nil {
		return nil, err
	}
	s.cachePut(scope, "r:"+h, r)
	return r, nil
}

func (s *Store) snapshot(ctx context.Context, scope Scope, h string) ([]File, error) {
	if v, ok := s.cacheGet(scope, "s:"+h); ok {
		f, _ := v.([]File)
		return f, nil
	}
	data, err := s.object(ctx, scope, h)
	if err != nil {
		return nil, err
	}
	f, err := decodeSnapshot(data)
	if err != nil {
		return nil, err
	}
	s.cachePut(scope, "s:"+h, f)
	return f, nil
}

// state returns a revision and its files; both empty for rev "".
func (s *Store) state(ctx context.Context, scope Scope, rev string) (*Revision, map[string]File, error) {
	if rev == "" {
		return nil, map[string]File{}, nil
	}
	r, err := s.revision(ctx, scope, rev)
	if err != nil {
		return nil, nil, err
	}
	files, err := s.snapshot(ctx, scope, r.Snapshot)
	if err != nil {
		return nil, nil, err
	}
	m := make(map[string]File, len(files))
	for _, f := range files {
		m[f.Path] = f
	}
	return r, m, nil
}

func (s *Store) filesAt(ctx context.Context, scope Scope, rev string) (map[string]File, error) {
	_, m, err := s.state(ctx, scope, rev)
	return m, err
}

func (s *Store) content(ctx context.Context, scope Scope, h string) ([]byte, error) {
	return s.object(ctx, scope, h)
}
