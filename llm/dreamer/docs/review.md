---
title: Review and feedback
weight: 40
summary: "Proposals, accept, reject and comment, partial accepts, auto-merge, and how feedback reaches later dreams."
---

A dream never writes to the collection directly. It stores a `Proposal`:

| Field | What it holds |
| ----- | ------------- |
| `Status` | `open`, `merged`, `rejected`, `superseded` or `no_change` |
| `Report` | the backend's summary, ops (without content) and findings |
| `Accepted` | the ops that passed the [guardrails](guardrails.md), with content |
| `Rejected` | the refused ops and ignored workspace changes, with reasons |
| `Changes` | the accepted ops as a changeset against `Base` |
| `Spend`, `BudgetExhausted` | what it cost; whether the budget ran out |
| `Evidence` | the evidence the dream saw, as short excerpts |
| `Feedback` | the review so far |

A proposal with no accepted change is `no_change`: nothing to review,
though its findings and rejections may still be worth reading.

## Reviewing

```go
ps, _ := d.Proposals(ctx, scope) // newest first
p := ps[0]

d.Accept(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Text: "Good."})
d.Accept(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Ops: []int{0, 2}}) // only these ops
d.Reject(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Text: "Keep the old note: we still use it."})
d.Comment(ctx, scope, p.ID, dreamer.Feedback{Author: "bob", Text: "Prefer one note per tool."})
```

- `Accept` commits the changes from the proposal's base revision. This is
  the same three-way merge as any llm/memory session commit, so edits made
  to the collection during review merge cleanly, or end as conflict
  siblings that the next dream folds. The commit is idempotent: `Accept`
  can be retried after an error.
- With `Ops`, only those accepted ops are merged, replayed in order on the
  base. An op that needs one that was left out (an update of a note another
  op creates) fails with `ErrInvalidOption`.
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

## One open proposal

While a proposal of a collection is open, `Run` fails with
`ErrDreamOpen`. `Plan{Supersede: true}` marks the open one `superseded` and
dreams again. Old proposals beyond `WithKeepProposals` (100) are deleted
once decided. Their history stays in the state collection's revisions.
