---
title: Enforcing an approval
weight: 1
summary: "The order of calls in an enforcer, what an approval is bound to, who may approve and what happens when the policy changes."
---

An approval never stands above your policy. Ask the policy first, every time.

1. Evaluate your policy. Denied: stop. Allowed: run. Approval required: go on.
2. Build the [Operation](../operation.go) from what you are about to do, and
   call `Request`. A repeated request joins the open one.
3. If the state is `approved`, go to step 5. Otherwise answer "pending" with the
   request ID.
4. The client retries, polls, or is told by your application. `Wait` blocks
   with a timeout you choose.
5. Evaluate the policy **again**, then call `Consume` with the operation and the
   requirement the policy returns now.
6. `Consume` returned nil: run the operation and record the outcome.

## What to put in the operation

Only what is hashed is approved. Put every value that changes the effect into
`Resource` or `Parameters`; for a large input, its SHA-256. Take the values
from the thing you will execute, not from a description the client sent.

`Parameters` takes plain JSON data. A struct is refused, because fields could
silently be missing from its JSON form.

Show approvers `Operation.Summary`, which renders the hashed data and escapes
characters that could disguise it. It does not detect letters that merely look
alike, and a resource name alone may not tell an approver what is at stake.

## Who may approve

Your [Resolver](../types.go) says whether an actor is in a step's group. It is
asked when the actor votes, not again at use, so removing somebody from a group
does not undo a vote they gave. Use `Revoke` for that.

By default the requester and the executor cannot approve. A person can approve
the request of their own agent. A [Requirement](../types.go) changes this:

| Field | Effect |
| ----- | ------ |
| `AllowSelfApproval` | the requester and the executor may approve |
| `ExcludeOriginator`, `ExcludeOwner` | these identities may not |
| `DistinctApprovers` | one person counts in one step only |
| `MinGroups` | the steps must name at least this many groups |

Without `DistinctApprovers`, one person who is in two groups can satisfy two
steps. Identities are compared as plain strings.

A UI that sends a vote should set `Vote.Step` to the step it showed, so that a
repeated call cannot count for the next step.

## Policy changes

Pass the requirement your policy returns **now** to `Consume` and `Request`.

- The votes must meet it. If two approvers are needed now and one voted,
  `Consume` returns `ErrInsufficient`, spends nothing, and the request is
  pending again with the new requirement. Votes that still count are kept.
- A shorter `ValidFor` or fewer `Uses` apply at once.
- `Request` makes an open request take over a requirement that the stored one
  does not cover. It does not swap a stricter stored requirement for a weaker
  one.

`Requirement.Invalidation` can end approvals instead:

| Strategy | The request becomes `invalidated` when |
| -------- | ------------------------------------- |
| `revalidate` (default) | never; the requirement is checked as above |
| `invalidate_on_change` | `PolicyDigest` differs |
| `invalidate_on_any_change` | `Revision` differs |
| `invalidate_on_material_change` | steps, exclusions, validity, uses or `Permission` differ |

The strategy of the stored requirement and that of the current one both apply.
The change is noticed when the request is used or requested again, not when you
change the policy: a policy that was changed and changed back in between goes
unnoticed. To end approvals at once, `List` and `Revoke` them (or `Cancel`
pending ones).

Whoever calls `Consume` and `Request` is trusted to pass the policy's real
requirement: a weaker one is accepted.
