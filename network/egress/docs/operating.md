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

## Audit

The gateway records. The Decider says with `Verdict.AuditRequired` that an
operation must not run without its record: every operation that uses a
credential or an approval, and those a rule marks with `audit.require`. Rules
can only make this stricter.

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

- Only the explicit proxy and the protocols `http` and `connect` are judged.
  Any other entry or protocol is refused.
- A tunnel shows the host and port only.
- Rules do not see headers or bodies, and an approval does not cover headers.
- The reason text of a denying rule is shown to the client. Put no secrets in
  it.
- An approval is spent before the request runs. If the gateway then refuses,
  or the process stops, that use is lost.
- An approval with no uses left cannot be revoked. End what it started with the
  rules, the emergency document or `Disconnect`.
- A re-decision refuses what the rules now deny. It does not collect further
  votes, or apply an invalidation strategy, for an approval already spent.
- Which flows spent an approval is kept in memory. After a restart, or in
  another process, such a flow is refused at its next re-decision. At most
  `WithMaxApprovedFlows` are kept; each for five minutes after its last
  decision.
- A retry after a rejection files a new request. The approval manager's limit
  of pending requests is the only bound.
