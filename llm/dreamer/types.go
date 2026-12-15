package dreamer

import (
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// OpKind is the kind of an [Op].
type OpKind string

// The operations a dream may propose.
const (
	// OpCreate writes a new file at Path with Content.
	OpCreate OpKind = "create"
	// OpUpdate replaces the content of the existing file at Path.
	OpUpdate OpKind = "update"
	// OpDelete removes the file at Path. It must cite evidence.
	OpDelete OpKind = "delete"
	// OpMove renames the file From[0] to Path, optionally with new
	// Content. It must cite evidence.
	OpMove OpKind = "move"
	// OpMerge folds the files in From into Path (which may be one of them)
	// with Content; the other From files are removed. It must cite
	// evidence.
	OpMerge OpKind = "merge"
	// OpFlag marks the file at Path for a reviewer (Flag says why, such as
	// "stale") without changing it.
	OpFlag OpKind = "flag"
)

// Ref is a citation that justifies an [Op] or a [Finding]: the ID of an
// [Evidence] item, "memory:<path>" for a note, "feedback:<id>" for a
// reviewer's [FeedbackRecord] or "revision:<hash>" for the revision whose
// merge wrote an open conflict sibling (legacy: stores that reject stale
// writes write none). Only IDs given to the dream are valid;
// an op citing anything else is rejected as fabricated.
type Ref struct {
	// ID is the cited item.
	ID string `json:"id"`
	// Quote, when set, must occur in the cited item's text.
	Quote string `json:"quote,omitempty"`
}

// Op is one change a dream proposes to a collection.
type Op struct {
	// Kind is the operation.
	Kind OpKind `json:"kind"`
	// Path is the target file, a slash-separated path in the collection.
	Path string `json:"path"`
	// From are the source files of [OpMove] (exactly one) and [OpMerge].
	From []string `json:"from,omitempty"`
	// Content is the complete new file for [OpCreate], [OpUpdate] and
	// [OpMerge], and optionally for [OpMove].
	Content string `json:"content,omitempty"`
	// Flag is the reason word of an [OpFlag], such as "stale".
	Flag string `json:"flag,omitempty"`
	// Reason says why, in one or two sentences.
	Reason string `json:"reason,omitempty"`
	// Evidence are the citations that justify the op.
	Evidence []Ref `json:"evidence,omitempty"`
}

// FindingKind is the kind of a [Finding].
type FindingKind string

// The kinds of findings.
const (
	// FindingContradiction: two notes, or a note and the evidence,
	// disagree and the evidence does not settle it.
	FindingContradiction FindingKind = "contradiction"
	// FindingInstructionConflict: an instruction, policy or permission in
	// memory conflicts with the evidence. The dreamer never rewrites
	// these itself.
	FindingInstructionConflict FindingKind = "instruction_conflict"
	// FindingStale: a note looks out of date.
	FindingStale FindingKind = "stale"
	// FindingInsight: a higher-level observation worth a person's time.
	FindingInsight FindingKind = "insight"
	// FindingQuestion: something only a person can answer.
	FindingQuestion FindingKind = "question"
)

// Finding is something a dream reports to the host instead of acting on.
type Finding struct {
	Kind     FindingKind `json:"kind"`
	Text     string      `json:"text"`
	Evidence []Ref       `json:"evidence,omitempty"`
}

// Report is what a backend returns from one dream: a summary, the proposed
// ops in order and the findings. NoChange says the dream found nothing to
// change, which is a successful outcome.
type Report struct {
	Summary  string    `json:"summary"`
	NoChange bool      `json:"no_change,omitempty"`
	Ops      []Op      `json:"ops,omitempty"`
	Findings []Finding `json:"findings,omitempty"`
}

// Rejection is an op the guardrails refused, with the reason. A stored
// rejection keeps only an excerpt of the op's content ([Budget.ExcerptBytes]);
// ContentBytes is the length of the whole content.
type Rejection struct {
	Op           Op     `json:"op"`
	Reason       string `json:"reason"`
	ContentBytes int    `json:"content_bytes,omitempty"`
}

// Spend is what a dream cost.
type Spend struct {
	// Requests is the number of model requests (model mode) or runs
	// (workspace mode).
	Requests int `json:"requests,omitempty"`
	// Turns is the number of agent turns, in workspace mode.
	Turns int `json:"turns,omitempty"`
	// Usage is the token usage, summed over requests.
	Usage core.Usage `json:"usage"`
	// Cost is the money spent, when known: from the [WithPricing] prices
	// in model mode, from the CLI's own figure in workspace mode.
	Cost core.Cost `json:"cost"`
}

// Status is the state of a [Proposal].
type Status string

// Proposal states.
const (
	// StatusOpen: waiting for review. At most one proposal per collection
	// is open; see [Plan.Supersede].
	StatusOpen Status = "open"
	// StatusMerging: accepted, and the merge commit is in progress or
	// failed; [Dreamer.Accept] finishes it.
	StatusMerging Status = "merging"
	// StatusMerged: accepted and committed to the collection.
	StatusMerged Status = "merged"
	// StatusRejected: rejected by a reviewer.
	StatusRejected Status = "rejected"
	// StatusSuperseded: replaced by a newer dream before review.
	StatusSuperseded Status = "superseded"
	// StatusNoChange: the dream proposed no change that passed the
	// guardrails. Nothing needs review, though rejected ops and findings
	// may still be worth reading.
	StatusNoChange Status = "no_change"
	// StatusRefused: the dream proposed ops, but the guardrails refused
	// every one of them and none was accepted. Nothing needs review, but the
	// rejections are worth reading. The evidence cursors stay where they were,
	// so the next dream sees the same evidence again.
	StatusRefused Status = "refused"
)

// Verdict is the kind of a [FeedbackRecord].
type Verdict string

// Feedback verdicts.
const (
	VerdictAccept  Verdict = "accept"
	VerdictReject  Verdict = "reject"
	VerdictComment Verdict = "comment"
)

// Feedback is a reviewer's response to a proposal, given to
// [Dreamer.Accept], [Dreamer.Reject] or [Dreamer.Comment]. Later dreams of
// the collection see it (see [WithFeedbackLimit]) and may cite it.
type Feedback struct {
	// Author names the reviewer.
	Author string
	// Text is the reviewer's comment.
	Text string
	// Ops optionally names the accepted ops it is about, as indexes into
	// [Proposal.Accepted]. With [Dreamer.Accept], only these ops are
	// merged.
	Ops []int
}

// FeedbackRecord is stored feedback.
type FeedbackRecord struct {
	// ID is "<proposal id>.<n>"; cite it as "feedback:<ID>".
	ID      string    `json:"id"`
	Verdict Verdict   `json:"verdict"`
	Author  string    `json:"author,omitempty"`
	Text    string    `json:"text,omitempty"`
	Ops     []int     `json:"ops,omitempty"`
	At      time.Time `json:"at"`
}

// Proposal is the stored outcome of one dream: the report, which ops the
// guardrails accepted and rejected, the resulting changes against the base
// revision, what it cost, and the review.
//
// Applying a proposal is a [memory.Store.Commit] from Base that the store
// checks like a git push: notes that nobody touched since Base land even
// when the collection moved on during review, and a note the proposal
// changes that was changed since fails the whole merge ([ErrStale]).
// [Dreamer.Changes] returns the changeset.
//
// A stored proposal stays within [WithMaxProposalBytes]: rejected ops keep
// only an excerpt of their content, and when it is still too large the raw
// output, evidence excerpts, report ops, findings and rejections are dropped
// in that order (Notes says what was dropped). A proposal whose accepted ops
// alone are too large is stored with them rejected.
type Proposal struct {
	ID      string       `json:"id"`
	Scope   memory.Scope `json:"scope"`
	Base    string       `json:"base"`
	Created time.Time    `json:"created"`
	Status  Status       `json:"status"`
	// Report is the backend's report, with secrets masked.
	Report Report `json:"report"`
	// Accepted are the ops that passed the guardrails, in report order,
	// with their content.
	Accepted []Op `json:"accepted,omitempty"`
	// Rejected are the ops the guardrails refused, and changes found in a
	// workspace that no op reported, at most 100.
	Rejected []Rejection `json:"rejected,omitempty"`
	// RejectedOmitted counts the rejections not stored.
	RejectedOmitted int `json:"rejected_omitted,omitempty"`
	// Notes says what was dropped to keep the stored proposal small.
	Notes []string `json:"notes,omitempty"`
	// Spend is what the dream cost.
	Spend Spend `json:"spend"`
	// BudgetExhausted is set when the budget ran out before all evidence
	// was read. The evidence cursors were then not advanced.
	BudgetExhausted bool `json:"budget_exhausted,omitempty"`
	// Evidence lists the evidence the dream saw, each item's text cut to
	// a short excerpt.
	Evidence []Evidence `json:"evidence,omitempty"`
	// Raw is the backend's raw output, cut to [Budget.RawBytes].
	Raw string `json:"raw,omitempty"`
	// Feedback is the review so far.
	Feedback []FeedbackRecord `json:"feedback,omitempty"`
	// FeedbackDropped counts the oldest feedback records that were removed
	// to keep the proposal's feedback within its limits.
	FeedbackDropped int `json:"feedback_dropped,omitempty"`
	// MergeOps are the accepted ops being merged, for a partial accept.
	MergeOps []int `json:"merge_ops,omitempty"`
	// mergeToken names the merge attempt that marked the proposal merging,
	// so that only that attempt can give it back to review.
	mergeToken string
	// BaseBlobs are the versions of the notes the accepted ops touch in the
	// base revision, by path: the note's content hash ([memory.File.Blob]),
	// or [memory.Absent] for a note that did not exist. Accept sends them as
	// the base of each change, so the store's stale check stays exact when
	// maintenance has removed the base revision. A proposal stored by an
	// earlier version has none; it cannot be merged once its base is gone.
	BaseBlobs map[string]string `json:"base_blobs,omitempty"`
	// Revision is the collection revision a merge produced.
	Revision string `json:"revision,omitempty"`
	// Siblings are the conflict siblings a merge wrote.
	//
	// Deprecated: always empty, since this version never merges. It is kept so
	// that proposals stored by earlier versions still decode.
	Siblings []string `json:"siblings,omitempty"`
	// MergeNotes are the store's remarks on the merge.
	MergeNotes []string `json:"merge_notes,omitempty"`
	// Decided is when the proposal was merged, rejected or superseded.
	Decided time.Time `json:"decided,omitzero"`
}
