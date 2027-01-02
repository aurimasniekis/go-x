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

### Open flows and the age of the rules

An allowing Verdict tells the gateway when to decide its flow again
(`Revalidate`); the gateway uses the shorter of that and
`gateway.WithRevalidate`. A `*live.Value` states its maximum age, so it needs
nothing more:

```go
decider, err := egress.New(rules, emergency,
    egress.WithRevalidate(30*time.Second), // the ceiling; one minute by default
)
```

With the age of both sets known, a flow is decided again when the first of them
would go stale without a new confirmation, and at least every `WithRevalidate`.
So an open flow ends when rules pass their maximum age, within the gateway's
least interval of one second and the time a decision takes. Identity revocation
and `Invalidate` work as before.

The age of a set is known for a source that is an
[AgedSource](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#AgedSource)
and has a `Status` method as `*live.Value` has one. For any other source, every
open flow is decided again **every second**. That is safe and costs a decision
per flow per second. Mind that cost with many open flows: the gateway cuts a
flow that gets no turn for its re-decision.

[Aged](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#Aged)
states the age of a source that has a `Status` method but no `MaxAge`, such as
your own wrapper around a `*live.Value`. It also gives an `AgedSource` a shorter
age for re-decisions; the shorter of the two counts. It does not change when the
source itself starts to refuse.

- A longer age than a source that states none enforces lets flows run on stale
  rules for the difference. Give `WithClock` the clock of the sources.
- `New` refuses an age that is not positive, so also a zero `live.Value`.
- An age never makes checks rarer than `gateway.WithRevalidate`, whose default
  is one minute: for a ceiling above that, set both.
- The interval also bounds how soon a change that was never passed to
  `Invalidate`, such as a revoked approval, reaches a flow.

## What a re-decision costs

Every re-decision evaluates the rules again. For a flow that spent an approval it
also reads the approval store once, and a failed read cuts the flow. Whether a
host may be tunneled is evaluated for each grant policy on its own, so tunnels
cost more with many grant policies. Measure with your rules and your number of
open flows.

## Asking why

[Explain](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#Decider.Explain)
takes the operation the gateway would pass and answers as `Decide` answers a
first decision, by the same code, with the trace of every evaluation.
`Explanation.Rules` lists the rules that matched or failed, with their layer
and policy. It files and spends no approval and records nothing, so it says
`approval_required` also where an approval already waits to be used, and it
does not read the body.

Build the operation with `ConnectOperation` or `RequestOperation`, which write
the host, port and `WillInspect` as a gateway of the explicit proxy does:

```go
op, err := egress.RequestOperation(id, "GET", "https://api.example.com/items")
if err != nil {
    return err
}
e, err := decider.Explain(ctx, op)

// A connection: excepted is what the gateway got with WithTunnelExceptions.
op, err = decider.ConnectOperation(id, "pinned.example.com:443", excepted)
```

`RequestOperation` does not rewrite paths. It refuses one with a percent sign,
an empty, `.` or `..` segment or a character the gateway would encode; set
`Path` yourself, as the gateway sends it, to ask about such a request. Neither
helper sets `Name` and `Resource`, which come from your `gateway.Classifier`:
set them if your rules read them.

[ExplainResolve](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#Decider.ExplainResolve)
does the same for a name lookup, with the answer in `Explanation.Resolution`.

### Why a tunnel or a lookup is refused

`Explanation.Blocker` names the document, layer, policy and rule that stand
against a tunnel refused with `tunnel_refused`, and `Explanation.Tunnel` says it
in words:

| Field | Meaning |
| ----- | ------- |
| `Needs` | the rule asks for these, such as `credential.use`, which only an inspected request can carry out |
| `Failed` | the rule could not be evaluated without the request |
| `RuleOrder` | it failed because it reads `request` before a condition that does not hold here; put that condition first |

`RuleOrder` looks at conditions joined with `&&` at the top of an expression
only, so it is false for an order problem inside `||`. It speaks of the named
rule: another rule may block too. A lookup has a `Blocker` when a rule would
allow it, or hold it for an approval, but asks for something a lookup cannot
carry out. What denies is in `Explanation.Rules`; when no rule is there,
nothing allows.

Rules that demand both `tls.mode` values are an error of `Decide` and `Resolve`.
The explanations report them as a refusal, with `Explanation.Conflict` set.

Traces hold what the rules read, among them the query as the workload sent it
and the identity's attributes. Show an explanation to operators, not to the
workload: the gateway sends the client none of it. The Decider holds references
to credentials, never their values.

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

`Decider.Resolve` returns `AuditRequired` too. Nothing records a lookup by
itself, [network/dns](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/dns) neither: your handler has to, and refuses the
lookup if it cannot.

## Ending what runs

| To end | Do |
| ------ | -- |
| one workload | revoke its identity, then `Gateway.Disconnect` |
| a destination or an action | publish it in the emergency document, then `Invalidate` |
| what an approval with uses left runs | `Manager.Revoke`, then `Invalidate` |
| what the rules no longer allow | publish the rules, then `Invalidate` |

Without `Invalidate`, a flow ends at its next re-decision, at most the
`Revalidate` of its Verdict later (see [Rules and
freshness](#rules-and-freshness)).

## Limits

- The protocols `http`, `connect` and `websocket` are judged, through the
  explicit proxy, a transparent listener, for `connect` a forwarded port, or for
  requests a service endpoint. The rules see the endpoint's name; apart from
  that the way in changes no answer. Any other entry or protocol is refused.
- The messages of a WebSocket are not seen. A re-decision that no longer allows
  the upgrade, or that has a body limit, cuts the connection.
- A tunnel shows the host and port only. It is opaque and can carry a WebSocket
  without `websocket.allow`. A rule that reads `request`, also
  `request.websocket`, and applies to the host refuses the tunnel; see
  [Writing rules](rules.md).
- Rules do not see headers or bodies, and an approval does not cover the
  headers a client sends.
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
