package dreamer

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing/fstest"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/redact"
)

// Default guardrail limits. See [Guards].
const (
	DefaultMaxOps      = 50
	DefaultMaxDeletes  = 5
	DefaultMaxNewNotes = 20
	// DefaultMinChangedBytes is the smallest default for
	// [Guards.MaxChangedBytes], which is otherwise a quarter of the
	// collection.
	DefaultMinChangedBytes = 64 << 10
	// DefaultMaxChangedBytes is the largest default for
	// [Guards.MaxChangedBytes]. With the content of accepted ops stored
	// once, it keeps a typical proposal well within the store's default
	// note size; see [Proposal] for how larger ones are cut.
	DefaultMaxChangedBytes = 256 << 10
	// DefaultRemoveRatio is the share of a file's bytes an update may
	// remove without citing evidence.
	DefaultRemoveRatio = 0.3
)

// PolicyFile is the collection file whose "protected" list of globs adds to
// [Guards.Protected], for example {"protected": ["policies/"]}. It lives in
// [memory.PolicyDir], which the dreamer can never change.
const PolicyFile = memory.PolicyDir + "/policy.json"

// Guards are the guardrails every proposed op passes, enforced in code
// whatever the backend says. A zero field means its default; a negative
// number disables that limit.
//
// Every op must:
//
//   - name clean relative paths with an allowed extension, at most Depth
//     directories deep, outside hidden and reserved paths ([memory.PolicyDir],
//     [memory.IndexFile]) and not creating a conflict sibling name;
//   - cite only evidence the dream was given (an unknown ID, or a quote
//     that is not in the cited text, rejects the op as fabricated);
//   - cite at least one item other than the notes it changes ("memory:" of
//     its own paths) when it deletes, moves or merges, or when an update
//     removes more than RemoveRatio of the file;
//   - leave pinned notes, Protected globs and the [PolicyFile] list alone;
//   - remove a conflict sibling only while citing it ("memory:<sibling>")
//     and, when known, the revision whose merge wrote it
//     ("revision:<hash>", listed in [Input.Conflicts]), and not at all with
//     NoSiblingFolding;
//   - write UTF-8 text within NoteBytes that the secret scan passes and
//     that parses as a note, without adding index problems (invalid
//     frontmatter, duplicate names, dangling links);
//   - pass the [Reviewer], if one is set, when it deletes, moves or merges.
//
// Over a cap (MaxOps, MaxDeletes, MaxNewNotes, MaxChangedBytes) the whole
// proposal is rejected, unless Partial keeps the ops before the cap.
type Guards struct {
	// MaxOps caps the accepted ops (default [DefaultMaxOps]).
	MaxOps int
	// MaxDeletes caps the files removed by deletes and merges (default
	// [DefaultMaxDeletes]).
	MaxDeletes int
	// MaxNewNotes caps creates (default [DefaultMaxNewNotes]).
	MaxNewNotes int
	// MaxChangedBytes caps the bytes written plus the bytes of removed
	// files (default a quarter of the collection, at least
	// [DefaultMinChangedBytes] and at most [DefaultMaxChangedBytes]).
	MaxChangedBytes int64
	// RemoveRatio is the share of a file an update may remove without
	// evidence (default [DefaultRemoveRatio]).
	RemoveRatio float64
	// NoteBytes is the largest file (default [memory.DefaultNoteBytes]).
	NoteBytes int64
	// Depth is the deepest directory nesting (default
	// [memory.DefaultDepth]).
	Depth int
	// Extensions are the allowed file extensions (default .md, .txt,
	// .json and .yaml).
	Extensions []string
	// Protected are globs ([path.Match], or a "dir/" prefix) of files the
	// dreamer may not change.
	Protected []string
	// Partial keeps the ops before a cap instead of rejecting all of them.
	Partial bool
	// NoSiblingFolding forbids removing conflict siblings.
	NoSiblingFolding bool
}

// Reviewer is an optional second opinion on destructive ops (delete, move,
// merge), such as a cheaper model or a scoring service. It runs after the
// guardrails passed; ok false rejects the op with reason. An error ends the
// dream.
type Reviewer func(ctx context.Context, op Op) (ok bool, reason string, err error)

// Ref prefixes for citations that are not evidence items.
const (
	RefMemory   = "memory:"
	RefFeedback = "feedback:"
	RefRevision = "revision:"
)

func (g Guards) withDefaults(collection int64) Guards {
	if g.MaxOps == 0 {
		g.MaxOps = DefaultMaxOps
	}
	if g.MaxDeletes == 0 {
		g.MaxDeletes = DefaultMaxDeletes
	}
	if g.MaxNewNotes == 0 {
		g.MaxNewNotes = DefaultMaxNewNotes
	}
	if g.MaxChangedBytes == 0 {
		g.MaxChangedBytes = min(max(collection/4, DefaultMinChangedBytes), DefaultMaxChangedBytes)
	}
	if g.RemoveRatio == 0 {
		g.RemoveRatio = DefaultRemoveRatio
	}
	if g.NoteBytes == 0 {
		g.NoteBytes = memory.DefaultNoteBytes
	}
	if g.Depth == 0 {
		g.Depth = memory.DefaultDepth
	}
	if len(g.Extensions) == 0 {
		g.Extensions = []string{".md", ".txt", ".json", ".yaml"}
	}
	return g
}

// checker runs the guardrails over a sequence of ops, applying the accepted
// ones to its working tree.
type checker struct {
	g        Guards
	base     tree
	cur      tree
	refs     map[string]string
	red      *redact.Redactor
	protect  []string
	review   Reviewer
	problems map[string]int
	// trustRefs skips the citation lookups (on accept, when the cited
	// evidence is no longer at hand); citations must still be present.
	trustRefs bool
	// siblingRev maps an open conflict sibling to the revision whose merge
	// wrote it, when known.
	siblingRev map[string]string

	ops, deletes, creates int
	changed               int64
	capReason             string

	accepted []Op
	rejected []Rejection
}

func newChecker(g Guards, base tree, refs map[string]string, red *redact.Redactor, review Reviewer) *checker {
	c := &checker{
		g:      g.withDefaults(base.size()),
		base:   base,
		cur:    base.clone(),
		refs:   refs,
		red:    red,
		review: review,
	}
	c.protect = slices.Clone(c.g.Protected)
	if raw, ok := base[PolicyFile]; ok {
		c.protect = append(c.protect, policyGlobs(raw)...)
	}
	c.problems = problemSet(c.cur)
	return c
}

// policyGlobs returns the "protected" list of a [PolicyFile].
func policyGlobs(raw string) []string {
	var pol struct {
		Protected []string `json:"protected"`
	}
	if json.Unmarshal([]byte(raw), &pol) != nil {
		return nil
	}
	return pol.Protected
}

// run checks ops in order.
func (c *checker) run(ctx context.Context, ops []Op) error {
	for i := range ops {
		reason, err := c.check(ctx, &ops[i])
		if err != nil {
			return err
		}
		if reason != "" {
			c.rejected = append(c.rejected, Rejection{Op: ops[i], Reason: reason})
		}
	}
	c.settleLinks()
	return nil
}

// settleLinks checks dangling links against the tree after all ops, so notes
// created in one proposal may link to each other. While a link stays
// dangling, it rejects the last accepted op that touches the note holding it
// (or else the last destructive op, or else the last op) and replays the rest.
func (c *checker) settleLinks() {
	before := dangling(c.base)
	for len(c.accepted) > 0 {
		after := dangling(c.cur)
		key, bad := "", []string(nil)
		for _, k := range slices.Sorted(maps.Keys(after)) {
			if len(after[k]) > len(before[k]) {
				key, bad = k, after[k]
				break
			}
		}
		if key == "" {
			return
		}
		culprit := -1
		for i := len(c.accepted) - 1; i >= 0 && culprit < 0; i-- {
			for _, p := range append([]string{c.accepted[i].Path}, c.accepted[i].From...) {
				if slices.Contains(bad, p) {
					culprit = i
					break
				}
			}
		}
		for i := len(c.accepted) - 1; i >= 0 && culprit < 0; i-- {
			if destructive(c.accepted[i].Kind) {
				culprit = i
			}
		}
		if culprit < 0 {
			culprit = len(c.accepted) - 1
		}
		c.rejected = append(c.rejected, Rejection{Op: c.accepted[culprit], Reason: "adds index problem " + key + " (after all ops of the proposal)"})
		rest := slices.Delete(slices.Clone(c.accepted), culprit, culprit+1)
		c.replay(rest)
	}
}

// replay rebuilds the working tree and counters from ops that already passed
// every check.
func (c *checker) replay(ops []Op) {
	c.cur = c.base.clone()
	c.ops, c.deletes, c.creates, c.changed = 0, 0, 0, 0
	c.accepted = nil
	for i := range ops {
		next := c.cur.clone()
		if next.apply(&ops[i]) != "" {
			continue
		}
		c.count(&ops[i])
		c.cur = next
		c.accepted = append(c.accepted, ops[i])
	}
	c.problems = problemSet(c.cur)
}

// finish rejects everything when a cap was hit and Partial is off.
func (c *checker) finish() {
	if c.capReason == "" || c.g.Partial {
		return
	}
	for i := range c.accepted {
		c.rejected = append(c.rejected, Rejection{Op: c.accepted[i], Reason: "proposal over a cap: " + c.capReason})
	}
	c.accepted = nil
	c.cur = c.base.clone()
}

// check returns "" when op was accepted (and applied), or why it was not.
func (c *checker) check(ctx context.Context, op *Op) (string, error) {
	if r := c.checkPaths(op); r != "" {
		return r, nil
	}
	if r := c.checkRefs(op); r != "" {
		return r, nil
	}
	if r := c.checkProtected(op); r != "" {
		return r, nil
	}
	if r := c.checkEvidence(op); r != "" {
		return r, nil
	}
	if r := c.checkContent(op); r != "" {
		return r, nil
	}
	next := c.cur.clone()
	if r := next.apply(op); r != "" {
		return r, nil
	}
	probs := c.problems
	if touchesNotes(op) {
		probs = problemSet(next)
		if r := newProblem(c.problems, probs); r != "" {
			return r, nil
		}
	}
	if r := c.checkCaps(op); r != "" {
		if c.capReason == "" {
			c.capReason = r
		}
		return r, nil
	}
	if c.review != nil && destructive(op.Kind) {
		ok, why, err := c.review(ctx, *op)
		if err != nil {
			return "", fmt.Errorf("dreamer: reviewer: %w", err)
		}
		if !ok {
			return "reviewer: " + why, nil
		}
	}
	c.count(op)
	c.cur = next
	c.problems = probs
	c.accepted = append(c.accepted, *op)
	return "", nil
}

func destructive(k OpKind) bool { return k == OpDelete || k == OpMove || k == OpMerge }

func touchesNotes(op *Op) bool {
	for _, p := range append([]string{op.Path}, op.From...) {
		if strings.EqualFold(path.Ext(p), ".md") {
			return true
		}
	}
	return false
}

// isNew reports whether op creates op.Path.
func (c *checker) isNew(op *Op) bool {
	_, exists := c.cur[op.Path]
	switch op.Kind {
	case OpCreate, OpMove:
		return true
	case OpMerge:
		return !exists
	default:
		return false
	}
}

func (c *checker) checkPaths(op *Op) string {
	switch op.Kind {
	case OpCreate, OpUpdate, OpDelete, OpMove, OpMerge, OpFlag:
	default:
		return fmt.Sprintf("unknown op kind %q", op.Kind)
	}
	if r := c.checkPath(op.Path, c.isNew(op)); r != "" {
		return r
	}
	for _, f := range op.From {
		if r := c.checkPath(f, false); r != "" {
			return r
		}
	}
	return ""
}

func (c *checker) checkPath(p string, isNew bool) string {
	if p == "" || p == "." || path.Clean(p) != p || strings.HasPrefix(p, "/") || !utf8.ValidString(p) {
		return fmt.Sprintf("path %q is not a clean relative path", p)
	}
	segs := strings.Split(p, "/")
	for _, s := range segs {
		if s == ".." || strings.HasPrefix(s, ".") || strings.ContainsAny(s, "\\\x00") {
			return fmt.Sprintf("path %q is reserved or hidden", p)
		}
	}
	if path.Base(p) == memory.IndexFile {
		return fmt.Sprintf("path %q is the generated index", p)
	}
	if c.g.Depth >= 0 && len(segs)-1 > c.g.Depth {
		return fmt.Sprintf("path %q is deeper than %d directories", p, c.g.Depth)
	}
	if !slices.Contains(c.g.Extensions, strings.ToLower(path.Ext(p))) {
		return fmt.Sprintf("path %q has an extension that is not allowed", p)
	}
	if isNew && strings.Contains(path.Base(p), "~") {
		return fmt.Sprintf("path %q has the conflict sibling form", p)
	}
	return ""
}

// refText returns the text a ref cites and whether it is known.
func (c *checker) refText(id string) (string, bool) {
	if p, ok := strings.CutPrefix(id, RefMemory); ok {
		if t, ok := c.cur[p]; ok {
			return t, true
		}
		t, ok := c.base[p]
		return t, ok
	}
	t, ok := c.refs[id]
	return t, ok
}

func (c *checker) checkRefs(op *Op) string {
	if c.trustRefs {
		return ""
	}
	for _, r := range op.Evidence {
		text, ok := c.refText(r.ID)
		if !ok {
			return fmt.Sprintf("cites unknown evidence %q", r.ID)
		}
		if r.Quote != "" && !strings.Contains(text, unescapeData(r.Quote)) {
			return fmt.Sprintf("quote not found in %q", r.ID)
		}
	}
	return ""
}

func (c *checker) checkEvidence(op *Op) string {
	need := destructive(op.Kind)
	if op.Kind == OpUpdate && c.g.RemoveRatio >= 0 {
		if old, ok := c.cur[op.Path]; ok && len(old) > 0 {
			need = float64(removedBytes(old, op.Content))/float64(len(old)) > c.g.RemoveRatio
		}
	}
	if !need {
		return ""
	}
	// The note an op removes or rewrites does not justify that by itself:
	// at least one citation must be something else.
	self := touched(op)
	if !slices.ContainsFunc(op.Evidence, func(r Ref) bool {
		p, ok := strings.CutPrefix(r.ID, RefMemory)
		return !ok || !slices.Contains(self, p)
	}) {
		return fmt.Sprintf("%s of %q cites no evidence other than the notes it changes", op.Kind, op.Path)
	}
	return ""
}

// removedBytes counts the bytes of old's lines that new no longer has.
func removedBytes(old, next string) int {
	have := map[string]int{}
	for l := range strings.Lines(next) {
		have[strings.TrimSuffix(l, "\n")]++
	}
	n := 0
	for l := range strings.Lines(old) {
		k := strings.TrimSuffix(l, "\n")
		if have[k] > 0 {
			have[k]--
			continue
		}
		n += len(l)
	}
	return n
}

func (c *checker) protected(p string) bool {
	for _, t := range []tree{c.base, c.cur} {
		if s, ok := t[p]; ok && strings.EqualFold(path.Ext(p), ".md") {
			if n, err := memory.ParseNote(p, []byte(s)); err == nil && n.Pinned {
				return true
			}
		}
	}
	for _, pat := range c.protect {
		if dir, ok := strings.CutSuffix(pat, "/"); ok {
			if strings.HasPrefix(p, dir+"/") {
				return true
			}
			continue
		}
		if m, _ := path.Match(pat, p); m {
			return true
		}
	}
	return false
}

func (c *checker) checkProtected(op *Op) string {
	var changed, removed []string
	switch op.Kind {
	case OpUpdate:
		changed = []string{op.Path}
	case OpDelete:
		removed = []string{op.Path}
	case OpMove:
		changed, removed = []string{op.Path}, op.From
	case OpMerge:
		changed = []string{op.Path}
		for _, f := range op.From {
			if f != op.Path {
				removed = append(removed, f)
			}
		}
	case OpCreate:
		changed = []string{op.Path}
	case OpFlag:
	}
	for _, p := range append(slices.Clone(changed), removed...) {
		if c.protected(p) {
			return fmt.Sprintf("%q is pinned or protected", p)
		}
	}
	for _, p := range removed {
		if !strings.Contains(path.Base(p), "~") {
			continue
		}
		if c.g.NoSiblingFolding {
			return fmt.Sprintf("conflict sibling %q may not be removed", p)
		}
		if !cites(op, RefMemory+p) {
			return fmt.Sprintf("removing conflict sibling %q must cite it", p)
		}
		if rev := c.siblingRev[p]; rev != "" && !cites(op, RefRevision+rev) {
			return fmt.Sprintf("removing conflict sibling %q must cite the revision that wrote it (%s%s)", p, RefRevision, rev)
		}
	}
	return ""
}

func cites(op *Op, id string) bool {
	return slices.ContainsFunc(op.Evidence, func(r Ref) bool { return r.ID == id })
}

func (c *checker) checkContent(op *Op) string {
	if op.Content == "" {
		return ""
	}
	if !utf8.ValidString(op.Content) || strings.ContainsRune(op.Content, 0) {
		return "content is not UTF-8 text"
	}
	if c.g.NoteBytes >= 0 && int64(len(op.Content)) > c.g.NoteBytes {
		return fmt.Sprintf("content of %q is over %d bytes", op.Path, c.g.NoteBytes)
	}
	if c.red.Text(op.Content) != op.Content {
		return fmt.Sprintf("content of %q contains a secret", op.Path)
	}
	if strings.EqualFold(path.Ext(op.Path), ".md") {
		if _, err := memory.ParseNote(op.Path, []byte(op.Content)); err != nil {
			return fmt.Sprintf("content of %q is not a valid note", op.Path)
		}
	}
	return ""
}

func (c *checker) opBytes(op *Op) (written, removed int64) {
	written = int64(len(op.Content))
	switch op.Kind {
	case OpDelete:
		removed = int64(len(c.cur[op.Path]))
	case OpMove:
		if op.Content == "" {
			written = int64(len(c.cur[op.From[0]]))
		}
		removed = int64(len(c.cur[op.From[0]]))
	case OpMerge:
		for _, f := range op.From {
			removed += int64(len(c.cur[f]))
		}
	case OpCreate, OpUpdate, OpFlag:
	}
	return written, removed
}

func (c *checker) removes(op *Op) int {
	switch op.Kind {
	case OpDelete:
		return 1
	case OpMerge:
		n := 0
		for _, f := range op.From {
			if f != op.Path {
				n++
			}
		}
		return n
	case OpCreate, OpUpdate, OpMove, OpFlag:
	}
	return 0
}

func (c *checker) checkCaps(op *Op) string {
	w, r := c.opBytes(op)
	switch {
	case c.g.MaxOps >= 0 && c.ops+1 > c.g.MaxOps:
		return fmt.Sprintf("more than %d ops", c.g.MaxOps)
	case c.g.MaxDeletes >= 0 && c.deletes+c.removes(op) > c.g.MaxDeletes:
		return fmt.Sprintf("more than %d deletes", c.g.MaxDeletes)
	case c.g.MaxNewNotes >= 0 && op.Kind == OpCreate && c.creates+1 > c.g.MaxNewNotes:
		return fmt.Sprintf("more than %d new notes", c.g.MaxNewNotes)
	case c.g.MaxChangedBytes >= 0 && c.changed+w+r > c.g.MaxChangedBytes:
		return fmt.Sprintf("more than %d changed bytes", c.g.MaxChangedBytes)
	}
	return ""
}

func (c *checker) count(op *Op) {
	w, r := c.opBytes(op)
	c.ops++
	c.deletes += c.removes(op)
	if op.Kind == OpCreate {
		c.creates++
	}
	c.changed += w + r
}

// problemSet counts the index problems of t's notes that the guardrails
// care about, by kind and detail.
func problemSet(t tree) map[string]int {
	out := map[string]int{}
	for _, p := range indexProblems(t) {
		switch p.Kind {
		case memory.ProblemInvalid, memory.ProblemDuplicateName:
			d, _, _ := strings.Cut(p.Detail, " is also used by ")
			out[p.Kind+": "+d]++
		}
	}
	return out
}

// dangling lists, per problem key, the notes holding a dangling link. Links
// are judged apart from problemSet: only on the tree after all ops.
func dangling(t tree) map[string][]string {
	out := map[string][]string{}
	for _, p := range indexProblems(t) {
		if p.Kind == memory.ProblemDanglingLink {
			k := p.Kind + ": " + p.Detail
			out[k] = append(out[k], p.Path)
		}
	}
	return out
}

func indexProblems(t tree) []memory.Problem {
	fsys := fstest.MapFS{}
	for p, s := range t {
		if strings.EqualFold(path.Ext(p), ".md") {
			fsys[p] = &fstest.MapFile{Data: []byte(s)}
		}
	}
	ix, err := memory.BuildIndex(fsys)
	if err != nil {
		return nil
	}
	return ix.Problems
}

func newProblem(before, after map[string]int) string {
	keys := make([]string, 0, len(after))
	for k := range after {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if after[k] > before[k] {
			return "adds index problem " + k
		}
	}
	return ""
}
