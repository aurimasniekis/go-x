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
| `network.connect` | a connection that may be tunneled or inspected, before anything else | absent | set |
| `http.request` | each request the gateway can see | set | set |
| `dns.resolve` | a name lookup, by `Decider.Resolve` | absent | 0 |

Nothing matching is a refusal.

`network.connect` is asked for a `CONNECT`, for a transparent TLS connection
and for a connection to a forwarded port. `destination.host` is the host of the
`CONNECT`, the server name the client sent (with the port the client connected
to), or the configured target of the forward. A forwarded port is a tunnel or
nothing: it needs a grant with `tls.mode: passthrough`, and in the gateway's
required mode also `WithTunnelExceptions`. With the passthrough
[TLS mode](inspection.md), any allow of the connection tunnels it.

## Attributes

| Name | Holds |
| ---- | ----- |
| `subject.id`, `subject.tenant`, `subject.attributes` | the identity the gateway established |
| `destination.host`, `destination.port` | where the operation goes; the host is lower case without a trailing dot |
| `service` | what `WithService` says about the destination, or `""` |
| `endpoint` | the name of the [service endpoint](#service-endpoints) the request came to, or `""` |
| `request.method`, `scheme`, `path`, `query` | the request as it goes upstream |
| `request.name`, `request.resource` | from the gateway's classifier; `""` and empty when it does not know the request |
| `request.websocket` | true for a request to upgrade to WebSocket |

Headers and bodies are not visible to rules.

The standard functions of the engine, such as `hostMatches`, are enabled.

A host written in a rule has to be in the form of `destination.host`, or it
never matches and a deny denies nothing. `Compile` refuses such a literal where
it is compared with `destination.host` (also behind `?.` and `??`) by `==`,
`!=`, `in` or `hostMatches` (upper case, a trailing dot, a port, an IP address
not in its shortest form), upper case in `startsWith`, `endsWith`, `contains`
and `glob`, and a trailing dot in `endsWith` and `glob`.

It does not find every one. These compile and match nothing:

- a port or a scheme in a part of a name, such as `endsWith ":443"` or
  `startsWith "https://"`
- an IPv4 address written as IPv6, `"::ffff:10.0.0.1"`: the host is `10.0.0.1`
- a literal compared another way, such as
  `any(["API.example.com"], # == destination.host)`
- a host that is computed, comes from `params` or is matched by a regular
  expression

Write those in the normal form yourself.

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
| `websocket.allow` | none | |
| `headers.request` | `set` (name: value), `remove` (names) | all of them; see [Headers](#headers) |
| `headers.response` | the same | the same |
| `limit.response` | `max` bytes, 0 for none | the smallest |

No other obligation type compiles, also one registered with an engine option,
and neither does a parameter this package cannot carry out. None of these types
can be `advice`, which nothing would carry out.

An approval, a credential and a body limit work on `http.request`. On
`network.connect` they refuse a tunnel and do nothing to a connection that is
inspected; see [TLS inspection](inspection.md). `Rules.Warnings` names such a
rule, also one with `websocket.allow`, if it compares `action` with
`network.connect` by `==` or `in`; another way of naming the action is not
recognized.

## Service endpoints

A request to a service endpoint of gateway/core is judged like any request,
with the scheme, host, port and path that go upstream, so a rule about the host
applies to it too. `endpoint` is the endpoint's name:

```text
action == "http.request" && endpoint == "models" && request.method == "POST"
```

To allow a destination only without an endpoint, test `endpoint == ""`. A name
that no rule allows is refused like anything else.

## Headers

```yaml
obligations:
  - type: headers.request
    parameters:
      set: {X-Team: build}
      remove: [X-Debug]
  - type: headers.response
    parameters: {remove: [Server]}
```

The obligations of all rules and layers that a decision takes are combined, and
the order they come in changes nothing: every removed name, and every set one.
Names are matched without regard to case, and `_` stands for `-`. Two values
for one name, or a name both set and removed, give no decision, which refuses;
within one rule that does not compile. Which rules a decision takes within one
policy is up to the policy's strategy.

**A value is not a place for a secret.** It is stored with the policy, shown by
`Explain` and, for a request header, to approvers. Credentials are attached by
`credential.use`. A rule does not compile when it names a header that
[gateway/core never changes](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#HeaderTransform),
or sets one whose name contains `token`, `secret`, `password`, `passwd`,
`apikey`, `credential`, `authorization` or `cookie` (dashes and underscores
aside), or `accesskey`, `subscriptionkey`, `passphrase`, `jwt` or `bearer`.
That reads names only: a secret under another name is not recognized. It also
refuses some names that hold no secret, such as `X-Max-Tokens`.

Two transforms are refused with the code `transform_refused`:

- On a service endpoint, a response transform of `Location`,
  `Content-Location` or `Refresh`. The Decider refuses it before an approval is
  filed or spent.
- A header named with `gateway.WithCredentialHeaders`. The Decider does not know
  these names, so only the gateway refuses it, after the decision: where an
  approval is needed, the approval is spent and every retry needs a new one. Keep
  those names out of rules.

## Response limit

`limit.response` is the most bytes of response body the client gets, as
`Verdict.MaxResponse` of gateway/core counts them. Without the obligation
nothing is limited.

## What needs inspection

Header transforms and a response limit work on `http.request` only. A tunnel is
refused when they apply to it, and a name lookup too, so test the action first.
A response limit also refuses a WebSocket upgrade, with `websocket_refused`.
These do not compile, since they could never be carried out:

- a transform or a limit in a rule that also demands `tls.mode: passthrough`,
  or whose condition names `network.connect` and not `http.request`,
- `limit.response` beside `websocket.allow`, or in a rule whose condition has
  `request.websocket` as one of its `&&` terms.

Open flows keep running while what applies to them gives the same transforms. A
published change of them, or a lower limit, cuts the flows at their next
re-decision.

## WebSocket

A request to upgrade to WebSocket is judged as the request it is, with the
action `http.request` and its method, path and query. Denials, the emergency
document, approvals, credentials and `audit.require` apply to it as to any
request. To run it also needs a rule that says so:

```yaml
- id: events
  when: action == "http.request" && destination.host == "api.example.com" && request.path == "/events"
  result:
    effect: allow
    obligations:
      - type: websocket.allow
```

For a request the gateway sees, no other allow permits an upgrade, because the
messages that follow are not decided or inspected. Without the obligation the upgrade is refused with code
`websocket_refused`, and so is one that a body limit applies to: the limit
could not be carried out. Only a grant layer may carry `websocket.allow`: in a
guard layer or the emergency document it does not compile, since those only
restrict.

The obligation does nothing to an ordinary request. A deny or an approval on a
path covers its upgrades and its ordinary requests alike. An approval of one
does not cover the other.

### Restricting only WebSockets

`request.websocket` lets a guard layer or the emergency document deny, or ask an
approval for, the upgrades of a host or path and nothing else:

```yaml
- id: no-events
  when: action == "http.request" && destination.host == "api.example.com" && request.websocket
  result:
    effect: deny
```

Added while connections are open, it cuts the open WebSockets and leaves
ordinary requests running. It allows nothing by itself: `websocket.allow` stays
necessary.

### Tunnels

A tunnel is opaque. It can carry a WebSocket without `websocket.allow`, and
there is no `request` in it, so `request.websocket` is missing, as
`request.method` is. A rule that reads a missing attribute fails, and a
failing rule refuses the tunnel: when it is asked whether a host may be
tunneled, such a rule stops the tunnel if the conditions before `request` hold.
So the deny above also refuses, and cuts, every tunnel to `api.example.com`, and
one without the host test every tunnel. To stop WebSockets that run through a
tunnel, stop the tunnel.

An open WebSocket is decided again like every flow. It is cut when the rules no
longer allow it, including when the obligation is withdrawn or a body limit
appears. Like any rule that applies to a host, one with `websocket.allow` keeps
that host from being tunneled.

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
credential reference, the classifier's name and resource, whether it is a
WebSocket upgrade, the endpoint's name, the headers of the request and of the
response that the rules set and remove, and the response limit. Approvers see
all of these, the body as its hash. A change of any of them needs a new
approval. `limit.body` is not part of it: the approval is for the exact body, by
its hash, so a changed limit cannot let another body through; it only decides
whether that one is sent. Whether the request may
already have been sent upstream (`Operation.SentUpstream`) is not covered.
Headers that the client sends are **not** covered: a header such as
`X-HTTP-Method-Override` can change what an upstream does with an approved
request. Refuse or strip such headers before they reach an upstream that obeys
them.

The method, path and query are stored with the request, where approvers can
read them. A token in a query string is stored and shown too.

A body longer than `WithMaxApprovedBody`, or than the gateway's buffer, cannot
be approved and is refused.
