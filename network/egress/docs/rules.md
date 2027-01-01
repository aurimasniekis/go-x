---
title: Writing rules
weight: 1
summary: "Attributes, actions, obligations and approvals of egress rules."
---

Rules are [policy/core](https://pkg.go.dev/github.com/aurimasniekis/go-x/policy/core)
policies, compiled with
[Compile](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#Compile).
Layers, strategies and expressions are the engine's. This page is about what
`egress` adds.

## Actions

| `action` | Asked for | `request` | `destination.port` |
| -------- | --------- | --------- | ------------------ |
| `network.connect` | a `CONNECT`, before anything else | absent | set |
| `http.request` | each request the gateway can see | set | set |
| `dns.resolve` | a name lookup, by `Decider.Resolve` | absent | 0 |

Nothing matching is a refusal.

## Attributes

| Name | Holds |
| ---- | ----- |
| `subject.id`, `subject.tenant`, `subject.attributes` | the identity the gateway established |
| `destination.host`, `destination.port` | where the operation goes; the host is lower case without a trailing dot |
| `service` | what `WithService` says about the destination, or `""` |
| `request.method`, `scheme`, `path`, `query` | the request as it goes upstream |
| `request.name`, `request.resource` | from the gateway's classifier; `""` and empty when it does not know the request |

Headers and bodies are not visible to rules.

The standard functions of the engine, such as `hostMatches`, are enabled.

## Test the action before the request

A rule that reads `request` where there is none fails, and a failing rule
refuses. Without an action test, a rule about one method would refuse every
connection it is asked about. Test the action first, then the host, then the
request:

```text
action == "http.request" && destination.host == "api.example.com" && request.method == "GET"
```

`?.` and `??` are refused on `request` when the rules are compiled: they would
make a rule quietly false where it cannot see the request, and so let a
connection be tunneled past it. They work on other attributes.

## Obligations

| Type | Parameters | Several in one decision |
| ---- | ---------- | ----------------------- |
| `credential.use` | `reference` | two different ones: no decision |
| `approval.require` | `approvers`; optional settings below | one step for each approvers name |
| `limit.body` | `max` bytes, 0 for none | the smallest |
| `tls.mode` | `mode`: `inspect` or `passthrough` | two different ones: no decision |
| `audit.require` | none | |

No other obligation type compiles, also one registered with an engine option,
and neither does a parameter this package cannot carry out.

## Approvals

A request needs an approval when a rule says `require_approval` or carries
`approval.require`. Somebody has to be named: `require_approval` without the
obligation refuses.

| Parameter | Default | Of several obligations |
| --------- | ------- | ---------------------- |
| `count` | 1 | the largest, for the same approvers |
| `uses` | 1 | the smallest |
| `valid_for`, `decide_in` | 15m, 1h | the shortest |
| `exclude_originator`, `exclude_owner`, `distinct_approvers` | false | true if any says so |
| `min_groups` | 0 | the largest |
| `allow_self_approval` | false | true only if all say so |
| `invalidation` | `revalidate` | all strategies apply |

The requester cannot approve their own request unless every rule allows it. A
person may approve what their own agent asked for.

The flow is the client's retry:

1. The request is refused with code `approval_required`, and
   `Verdict.Details["approval_id"]` names the pending request.
2. Somebody decides it with the approval manager.
3. The client sends the same request again. The rules are evaluated again, the
   approval is spent, and the request runs.

An approval covers the tenant and identity, the parties of `WithParties`, the
method, scheme, host, port, path, query, the SHA-256 of the body, the
credential reference and the classifier's name and resource. Anything else is a
different request. Request headers are **not** covered.

A body longer than `WithMaxApprovedBody`, or than the gateway's buffer, cannot
be approved and is refused.
