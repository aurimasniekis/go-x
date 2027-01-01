---
title: Revocation
weight: 3
summary: What cuts an open request, stream or tunnel, and how long it can take.
---

Every request, stream and tunnel is a flow with an identity, an operation and a
way to cut it.

| Event | What to call | Effect |
| ----- | ------------ | ------ |
| The policy changed | `Invalidate()` | every open flow is decided again; those refused are cut |
| A tunnel exception was removed | `Invalidate()` | its open tunnels are cut |
| An identity is revoked | `Disconnect(id)` | its flows are cut at once, without a decision |
| An identity expires | nothing | its flows are cut at `Identity.ExpiresAt` |
| An event was lost | nothing | every flow is decided again each `Revalidate` (1 minute) |
| The process stops | `Shutdown(ctx)` | waits, then cuts at the deadline |

```go
policy.OnChange(func() { g.Invalidate() })

func revoke(ctx context.Context, id string) error {
    if err := leases.Revoke(ctx, id); err != nil { // first: no new connections
        return err
    }
    g.Disconnect(id) // then: the open ones
    return nil
}
```

## Timing

- A request that arrives after `Invalidate` is decided by the new policy. One
  that is being decided when it is called is decided again before anything is
  sent.
- Open flows are decided at most 16 at a time. Until its turn a flow goes on.
- A re-decision that fails or takes longer than the decide timeout cuts the
  flow. So does one that has had no turn or no answer within
  `WithSweepDeadline` (30 seconds).
- Worst case: a flow that the new policy refuses is cut within twice the sweep
  deadline of `Invalidate`, since a re-decision that was already running is
  finished first. When the event was lost, add its `Revalidate` interval. A
  sweep that cannot keep up cuts flows that the policy still permits.
- A policy that can go stale should make the Decider return an error: new
  operations are refused, and open flows end at their next re-decision.

A re-decision calls the Decider with `first` false, the same `FlowID` and no
`BodyDigest`. Consume single-use approvals only when `first` is true, and
remember which flows did, so that they are still allowed while the policy
permits them.

## What a cut does

The client sees a broken connection or stream, never a response that looks
complete. Disconnecting or expiring an identity closes its inspected
connections; a refused request inside one ends only that request, while a
refused connection closes it with everything in it. Bytes already
sent upstream stay sent, so the audit event says `gateway.cancel`, not that the
operation failed.
