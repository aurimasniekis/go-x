---
title: Revocation
weight: 3
summary: What cuts an open request, stream or tunnel, and how long it can take.
---

Every request, stream, tunnel, upgraded connection and connection of a
transparent listener is a flow with an identity, an operation and a way to cut
it.

| Event | What to call | Effect |
| ----- | ------------ | ------ |
| The policy changed | `Invalidate()` | every open flow is decided again; those refused are cut |
| A tunnel exception was removed | `Invalidate()` | its open tunnels are cut |
| An identity is revoked, such as a workload's lease | revoke it in the authenticator, then `Disconnect(id)` | its flows are cut at once, without a decision |
| An identity expires | nothing | its flows are cut at `Identity.ExpiresAt` |
| An endpoint was removed or changed | `SetEndpoints(table)` | its flows are cut at once |
| A credential binding or a certificate authority was withdrawn | `CutWhere(match)` | the matching flows are cut at once, without a decision |
| An event was lost | nothing | every flow is decided again at the revalidation interval (1 minute) |
| The process stops | `Shutdown(ctx)` | waits, then cuts at the deadline; connections still being authenticated are refused at once |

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

## Revoking a workload

Revoking a lease alone does not end what is open. A connection is authenticated
once: a `CONNECT` when it arrives, a transparent connection before anything is
read from it. The requests in an inspected or transparent connection are not
authenticated again.

So after the lease is revoked, new connections are refused, but an open
connection still takes new requests, which the rules still judge, until one of
these:

- `Disconnect(id)` cuts it. It acts on this gateway only.
- The `ExpiresAt` read at authentication passes. Renewing the lease later does
  not move it, and an identity without one does not expire.

Plain requests that a client sends to the proxy are authenticated one by one.

## Cutting by what a flow uses

[CutWhere](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Gateway.CutWhere)
shows each open flow's identity, operation, credential reference and policy
revision. Withdraw the thing at its source first, then cut:

```go
g.CutWhere(func(f gateway.Flow) bool { return f.Credential == "repository/write" })
```

## The revalidation interval

An open flow is decided again after the shorter of `WithRevalidate` and the
`Revalidate` of its latest Verdict. `Revalidate` can make that more often, never
rarer; 0 or less leaves the gateway's interval, and less than 1 second counts as
1 second.

`WithRevalidate` is 1 minute by default, so a Verdict that asks for longer is
capped at 1 minute when the option is not set. For longer intervals, set
`WithRevalidate`.

## What a re-decision cuts

A re-decision does not change how a flow runs. It cuts the flow, or leaves it as
it is:

| The new Verdict | The open flow |
| --------------- | ------------- |
| does not allow, fails or names another credential | cut |
| has another `RequestHeaders` or `ResponseHeaders` (another name, value or set of names; case and order do not count) | cut |
| has a lower `MaxResponse`, or one where there was none | cut, whatever has been sent |
| has a higher `MaxResponse`, or none | runs on under the old limit |
| has another `MaxBody` | runs on under the old limit |
| for a tunnel: has a transform or a limit | cut |
| for a WebSocket: lacks `Upgrade`, or has `MaxBody` or `MaxResponse` | cut |

So a transform must not hold a value that differs from one decision of a flow
to the next, such as the time.

`Operation.SentUpstream` tells a re-decision that the gateway had started to
send the request or connect the tunnel, so a refusal may be too late to stop an
effect upstream. It is information only. It changes between decisions: never put
it in a digest that an approval is bound to.

A cut that arrives after the gateway has finished passing on a response leaves
the client's HTTP/1.1 connection usable, and its next request is decided anew. A
cut in the instant before, when the client may already have every byte, ends the
connection instead.

A cut that falls just as a request body ends, as does a `BodyDigest` read given
up then, can leave the server unable to read further requests on that
connection. Over HTTP/1 the answer then says `Connection: close`, and the
client connects again.

## Knowing when it has arrived

`Stats().Pending` counts the open flows that still run under a decision made
before the latest `Invalidate`. At zero, no open flow runs on an older
decision, so a process can report that it has caught up. A transparent
connection that has not been decided yet is not counted.

## Timing

- A request that arrives after `Invalidate` is decided by the new policy. One
  that is being decided when it is called is decided again before anything is
  sent.
- Open flows are decided at most 16 at a time. Until its turn a flow goes on.
- A re-decision that fails or takes longer than the decide timeout cuts the
  flow. So does one that has had no turn or no answer within
  `WithSweepDeadline` (30 seconds).
- Worst case: a flow that the new policy refuses is cut within 40 seconds of
  `Invalidate` with the defaults. That is the sweep deadline plus the shorter of
  the decide timeout and the sweep deadline, so never more than twice the sweep
  deadline: a re-decision that was already running is finished first, and the
  next one may wait its whole sweep deadline for a turn. When the event was
  lost, add the revalidation interval. A sweep that cannot keep up cuts flows
  that the policy still permits.
- The function of `WithTunnelExceptions` is asked again about an open tunnel and
  is not timed: one that does not return holds up the cut.
- A policy that can go stale should make the Decider return an error: new
  operations are refused, and open flows end at their next re-decision.

A re-decision calls the Decider with `first` false, the same `FlowID` and no
`BodyDigest`. Consume single-use approvals only when `first` is true, and
remember which flows did, so that they are still allowed while the policy
permits them.

## What a cut does

The client sees a broken connection or stream, not a response that looks
complete. A tunnel or transparent connection over TCP is reset, a TLS one
without the `close_notify` that would say the end was wanted, and a relayed one
from network/relay is aborted.

The upstream of a tunnel or forwarded port is reset too, on a cut and when
either side of it fails, so that an unfinished upload does not end as a finished
one does. After a normal end it gets a normal end.

The upstream of an upgraded connection is only closed, on a cut and on a failure
alike: the gateway has no way to reset it. The upstream cannot tell that from an
end unless the protocol carried over it says when it is complete, as a WebSocket
close message does. Two cases cannot show the difference:

- A connection that is neither TCP nor TLS and has no `Abort` method, such as
  one wrapped by a PROXY protocol listener, is only closed. In a protocol
  without its own framing, that looks like the end.
- An HTTP/1.0 client that gets a response of unknown length takes the end of
  the connection for the end of the response.

Disconnecting or expiring an identity closes its inspected
connections; a refused request inside one ends only that request, while a
refused connection closes it with everything in it. Bytes already
sent upstream stay sent, so the audit event says `gateway.cancel`, not that the
operation failed.

A response that is already completed is not cut: its event says `gateway.end`
(see [what the record of the end means](decisions.md#what-the-record-of-the-end-means)).

The code of that event is the cause of the cut, such as `revoked`, also when
closing a connection is what ends the requests in it. A request whose client
left before the cut keeps `client_gone`. The gateway can only go by what it has
noticed: a cut that arrives before it has seen the client leave is recorded as
the cut. A tunnel or upgraded connection that its client closes has ended, with
an empty code. A failure of the application's own code, such as a panic in
`Credentials`, is recorded as that failure.
