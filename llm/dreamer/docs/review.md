---
title: Review and feedback
weight: 40
summary: "Proposals, accept, reject and comment, partial accepts, auto-merge, and how feedback reaches later dreams."
---

A dream never writes to the collection directly. It stores a `Proposal`:

| Field | What it holds |
| ----- | ------------- |
| `Status` | `open`, `merging`, `merged`, `rejected`, `superseded`, `no_change` or `refused` |
| `Report` | the backend's summary, ops (without content) and findings |
| `Accepted` | the ops that passed the [guardrails](guardrails.md), with content |
| `Rejected` | the refused ops and ignored workspace changes, with reasons (content cut to an excerpt, at most 100) |
| `Spend`, `BudgetExhausted` | what it cost; whether the budget ran out |
| `Evidence` | the evidence the dream saw, as short excerpts |
| `Feedback` | the review so far (each text cut to 4 KiB) |
| `Revision`, `MergeNotes` | what the merge produced: the revision and the store's remarks (`Siblings` is deprecated and always empty: nothing is merged into siblings any more) |
| `Notes` | what was dropped to keep the stored proposal small |

`d.Changes(ctx, p)` returns the changeset an accept would commit, against
`Base` (or the head, when retention removed the base).

A stored proposal stays within `WithMaxProposalBytes` (1 MiB, the store's
default note size). Accepted content is stored once; rejected ops keep a
short excerpt and their length. When a proposal is still too large, the raw
output, evidence excerpts, report ops, findings and rejections are dropped
in that order, and as a last resort its accepted ops are rejected ("too
large to store"). The proposal is stored either way and the evidence cursors
advance (except for a `refused` proposal), so the next dream does not pay for the same evidence again. If the
store refuses the proposal as too large (its note limit is below
`WithMaxProposalBytes`), it is cut to 16 KiB and stored.

A proposal with no accepted change is `no_change`: nothing to review,
though its findings and rejections may still be worth reading. When the dream
proposed ops and the guardrails refused every one (a formatting mistake, say),
the status is `refused` instead, and the evidence cursors stay where they
were: the next dream is offered the same evidence again.

## Reviewing

```go
ps, _ := d.Proposals(ctx, scope) // newest first
p := ps[0]

d.Accept(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Text: "Good."})
d.Accept(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Ops: []int{0, 2}}) // only these ops
d.Reject(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Text: "Keep the old note: we still use it."})
d.Comment(ctx, scope, p.ID, dreamer.Feedback{Author: "bob", Text: "Prefer one note per tool."})
```

- `Accept` checks the stored ops against the [guardrails](guardrails.md)
  again, then commits the changes from the proposal's base revision. The
  store checks the commit like a git push:
  edits made to other notes during review do not matter, but when a note
  the proposal changes was changed since its base, nothing is merged.
  `Accept` then puts the proposal back to `open` and returns an error
  wrapping `ErrStale` (and `memory.ErrConflict`): `Reject` it, and the
  next dream works from the current notes. A note an op only cites
  (`memory:<path>` evidence) is not checked: a change to it during review
  does not make the proposal stale.
- If maintenance removed the proposal's base revision, `Accept` still
  detects a changed note: `Run` stored the version of every note the ops
  touch (`Proposal.BaseBlobs`) and `Accept` sends it as each change's base.
  A proposal stored by an earlier version has none and fails with
  `ErrStale`.
- `Accept` first marks the proposal `merging`, then commits, then marks it
  `merged`. The commit is idempotent: if `Accept` fails after the mark,
  the proposal stays `merging` and calling `Accept` again finishes it.
- With `Ops`, only those accepted ops are merged, replayed in order on the
  base. An op that needs one that was left out (an update of a note another
  op creates, a link to such a note) fails with `ErrInvalidOption`.
- `Reject` closes the proposal. `Comment` works on any proposal and decides
  nothing.

## Feedback reaches later dreams

Every accept, reject and comment is stored as a `FeedbackRecord` with an ID
such as `20261214t101500-1a2b3c4d.1`. The next dreams of the collection get
the most recent records (`WithFeedbackLimit`, 20 by default). Each record
comes with its proposal's summary and the ops it is about, in
`Input.Feedback` and in the prompt. The method tells the model not to
propose again what a reviewer rejected, unless new evidence changes the
picture. Ops may cite feedback as `feedback:<id>`.

## Auto-merge

`Plan{AutoMerge: true}` merges a proposal as soon as it is stored, but only
when every op passed the guardrails. A proposal with any rejection waits
for review. Enable it per collection where unattended changes are fine.
The proposal is stored first: when the merge then finds a changed note,
`Run` returns the open proposal together with an error wrapping `ErrStale`.

## One open proposal

While a proposal of a collection is open, `Run` fails with
`ErrDreamOpen`. `Plan{Supersede: true}` marks the open one `superseded` and
dreams again.

This holds across `Dreamer` values and processes that share a store, and
so does the review: of concurrent `Accept` and `Reject` calls on one
proposal, exactly one decides it, and the other fails with `ErrDecided`. A
dream that finds that another dream of the collection finished while it ran
is discarded with `ErrBusy`. See [scheduling](scheduling.md#state). Old proposals beyond `WithKeepProposals` (100) are deleted
once decided. Their history stays in the state collection's revisions.
