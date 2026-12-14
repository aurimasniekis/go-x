package dreamer

import (
	"context"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// Backend runs one dream: it reads an [Input] and returns a [Report] of
// proposed ops. Model (structured ops from any llm/core provider) and
// Headless (Claude Code editing a workspace) are the shipped backends;
// package dreamertest has a scripted one.
//
// A backend that edits files implements [WorkspaceBackend]; the dreamer
// then gives it a workspace folder and turns the edits it finds there into
// the ops' content, rejecting edits no op reported.
//
// Backends must be safe for concurrent use. A backend that runs out of budget
// returns its output so far with an error wrapping [ErrBudget].
type Backend interface {
	Dream(ctx context.Context, in *Input) (*Output, error)
}

// WorkspaceBackend is a [Backend] that edits a copy of the collection in a
// folder ([Input.Dir]) instead of returning file content in its ops.
type WorkspaceBackend interface {
	Backend
	// Workspace reports whether this backend needs a workspace.
	Workspace() bool
}

// Output is what a backend returns.
type Output struct {
	// Report is the proposed ops and findings.
	Report Report
	// Spend is what the dream cost.
	Spend Spend
	// Raw is the backend's raw output, for reviewers.
	Raw string
}

// File is one file of a collection.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Conflict is an open conflict sibling, a file `stem~name.md` that a store
// without [memory.WithRejectStale] wrote when it merged concurrent edits.
// Dreamer's own store rejects stale writes, which writes none, so this
// lists siblings written by merging stores (deprecated) that share the
// backend, such as an agent's own [memory.Store], and by earlier versions,
// until they are folded or deleted. A merge that finds notes changed during review is reported by
// [Dreamer.Accept] ([ErrStale]) instead.
type Conflict struct {
	// Sibling is the sibling's path; Of the note it conflicts with.
	Sibling string
	Of      string
	// Revision is the revision that wrote the sibling, citable as
	// "revision:<Revision>"; empty when history no longer has it.
	Revision string
}

// PastFeedback is a reviewer's feedback on an earlier proposal of the
// collection, shown to later dreams.
type PastFeedback struct {
	FeedbackRecord
	// Proposal and Summary identify the proposal it is about.
	Proposal string
	Summary  string
	// Ops are the ops the feedback names, or all accepted ops of the
	// proposal when it names none.
	Ops []Op
}

// Input is everything a backend gets for one dream. Backends treat it as
// read-only, apart from calling Check.
type Input struct {
	// Scope and Base are the collection and the revision the dream works
	// from.
	Scope memory.Scope
	Base  string
	// Now is the dreamer clock's time.
	Now time.Time
	// Files are the collection's files at Base, sorted by path.
	Files []File
	// Index is the rendered memory index ([memory.Render]).
	Index string
	// Problems are the index problems at Base.
	Problems []memory.Problem
	// Conflicts are the open conflict siblings written by merging stores
	// (deprecated; see [Conflict]).
	Conflicts []Conflict
	// Expired are notes whose expiry date has passed.
	Expired []string
	// Evidence is the new evidence, secrets masked, in source order.
	Evidence []Evidence
	// Feedback is recent reviewer feedback, newest first.
	Feedback []PastFeedback
	// Instructions are the host's extra instructions ([WithInstructions]).
	Instructions string
	// Budget is the dreamer's budget.
	Budget Budget
	// Dir is the workspace folder of a [WorkspaceBackend]: the
	// collection's files are in Dir/memory. Empty for other backends.
	Dir string

	scratch *checker
}

// MemoryDir is the sub-directory of [Input.Dir] holding the collection.
const MemoryDir = "memory"

// Check runs ops through the guardrails against the result of the ops
// accepted by earlier calls, and returns the accepted ops and the rejected
// ones. Backends that work in several steps (the Model backend does one
// request per evidence chunk) call it between steps, so later steps build on
// what will be accepted. The final word is the dreamer's own check of the
// whole report; Check does not call the [Reviewer] and does not apply caps
// across the whole proposal.
func (in *Input) Check(ctx context.Context, ops []Op) (accepted []Op, rejected []Rejection) {
	if in.scratch == nil {
		return nil, nil
	}
	c := in.scratch
	from, rfrom := len(c.accepted), len(c.rejected)
	_ = c.run(ctx, ops) // no reviewer: run never fails
	return append([]Op(nil), c.accepted[from:]...), append([]Rejection(nil), c.rejected[rfrom:]...)
}

// Current returns the collection's files after the ops Check accepted so
// far, sorted by path.
func (in *Input) Current() []File {
	if in.scratch == nil {
		return in.Files
	}
	t := in.scratch.cur
	out := make([]File, 0, len(t))
	for _, p := range t.paths() {
		out = append(out, File{Path: p, Content: t[p]})
	}
	return out
}
