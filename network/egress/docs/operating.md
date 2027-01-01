---
title: Running it
weight: 3
summary: "Freshness, the emergency document, audit, revocation and the limits."
---

## Rules and freshness

A [Source](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#Source)
is usually a `*live.Value[*egress.Rules]`. Its maximum age, one minute by
default, is how long rules are used without being confirmed. After that every
decision is an error, which the gateway answers with a refusal, and open flows
end at their next re-decision.

`WithDomains` gives identities their own source, for example one for each
tenant, each with its own maximum age.

Call `Gateway.Invalidate` when a source changes, as in the README.

## The emergency document

A second source, made with `CompileEmergency`, restricts on top of every rule
set: deny a destination, a tenant or an action during an incident. It must
exist. An empty document restricts nothing, and a missing or stale one refuses
everything, so give it a short maximum age and a source that is rarely down.

Its rules are asked about every action. One that reads `request` without
testing the action refuses every connection.

To stop something during an incident, use a deny. On a connection that is
inspected, an approval or a body limit on `network.connect` does nothing; on
`http.request` it works. Write hosts as [Writing rules](rules.md) says, and
check `Rules.Warnings` before publishing.

## Audit

The gateway records. The Decider says with `Verdict.AuditRequired` that an
operation must not run without its record: every operation that uses a
credential or an approval, and those a rule marks with `audit.require`. Rules
can only make this stricter.

`Verdict.Revision`, which the gateway records, is the revision of the rules,
`+` and the revision of the emergency document.

Other operations are best effort: they run, and the gateway counts what was
lost. For buffered auditing, give the gateway a recorder that succeeds once the
event is stored durably on the same machine.

`Decider.Resolve` returns `AuditRequired` too; the DNS server records.

## Ending what runs

| To end | Do |
| ------ | -- |
| one workload | revoke its identity, then `Gateway.Disconnect` |
| a destination or an action | publish it in the emergency document, then `Invalidate` |
| what an approval with uses left runs | `Manager.Revoke`, then `Invalidate` |
| what the rules no longer allow | publish the rules, then `Invalidate` |

Without `Invalidate`, a flow ends at its next re-decision, at most the
gateway's revalidation interval later.

## Limits

- The protocols `http`, `connect` and `websocket` are judged, through the
  explicit proxy, a transparent listener or, for `connect`, a forwarded port,
  with the same answer. Any other entry or protocol is refused.
- The messages of a WebSocket are not seen. A re-decision that no longer allows
  the upgrade, or that has a body limit, cuts the connection.
- A tunnel shows the host and port only. It is opaque and can carry a WebSocket
  without `websocket.allow`. A rule that reads `request`, also
  `request.websocket`, and applies to the host refuses the tunnel; see
  [Writing rules](rules.md).
- Rules do not see headers or bodies, and an approval does not cover headers.
- The reason text of a denying rule is shown to the client. Put no secrets in
  it.
- An approval is spent before the request runs. If the gateway then refuses,
  or the process stops, that use is lost.
- An approval with no uses left cannot be revoked. End what it started with the
  rules, the emergency document or `Disconnect`.
- A re-decision goes on only if the approval the flow spent still meets what
  the rules ask: the same credential, no added approver, count or exclusion, no
  shortened validity already passed, and no invalidation strategy that the
  change triggers. It collects no further votes: the client sends the request
  again. This holds for a request not sent yet and for one already running,
  which the Decider cannot tell apart, so a change of approval rules cuts
  running flows too.
- The rules are read again after the body of a request to be approved has
  arrived. A change after that reaches the request through `Invalidate`.
- Which flows spent an approval is kept in memory. After a restart, or in
  another process, such a flow is refused at its next re-decision. At most
  `WithMaxApprovedFlows` are kept, and of one tenant at most
  `WithMaxApprovedFlowsPerTenant` (1024); each for five minutes after its last
  decision.
- A retry after a rejection files a new request. The approval manager's limit
  of pending requests is the only bound.
