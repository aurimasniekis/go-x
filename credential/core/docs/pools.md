---
title: Pools
weight: 15
summary: "Several credentials behind one reference: choice, cooldown after 401 and 429, and exhaustion."
---

A `Pool` puts several credentials behind one reference, such as a few
accounts of the same service. Set it as `Binding.Pool` in place of a
`Provider`; the hosts, the tenant and the scheme stay those of the binding.

```go
pool, err := credential.NewPool([]credential.Member{
    {Name: "account-a", Provider: credential.File("/run/secrets/a")},
    {Name: "account-b", Provider: credential.File("/run/secrets/b")},
}, credential.WithStrategy(credential.RoundRobin))
if err != nil {
    return err
}
broker, err := credential.New([]credential.Binding{{
    Ref:    "api",
    Hosts:  []string{"api.example.com"},
    Scheme: credential.Bearer,
    Pool:   pool,
}})
```

## Choice

Each `Attach` picks one member that is not cooling down:

| Strategy | Picks |
| -------- | ----- |
| `Ordered` (default) | The first of the list; the others are fallbacks |
| `RoundRobin` | Each in turn |
| `LeastRecentlyUsed` | The one picked longest ago |

## Cooldown

`done(status)` tells the pool what the upstream answered. **Call it**: without
it no member ever cools down after an answer.

| Cause | Rests for | Option |
| ----- | --------- | ------ |
| 401 | 5 minutes | `WithCooldown(401, d)` |
| 429 | 1 minute | `WithCooldown(429, d)` |
| Other 4xx and 5xx | not at all | `WithCooldown(status, d)` |
| The provider failed, timed out or gave expired material | 10 seconds | `WithFailureCooldown(d)` |

A longer cooldown is never cut by a shorter one, and no rest lasts longer than
the longest configured one: after a clock steps back, the rest is cut to that
the next time the pool is used. After a 401 the member's provider gets the
refused version as `stale` the next time the member is picked, as for a single
provider.

A 401 for a `Version` that a later provider call has replaced is *late*. One
does not cool the member; two with no success (a status below 400) between
them do. This lets a member whose provider returns a new version on every call
cool down while requests overlap. It also means that two or more late answers
for a secret that really was replaced, with no success between, cool the member.

**The broker sends nothing again.** The 401 or 429 is the answer to that
request, also through `Broker.Transport`, which retries a 401 only for bindings
with a single provider. The next request takes another member.

A provider failure is different: nothing has been sent, so the same `Attach`
goes on to another member. `Observation.PassedOver` counts those.

## Resends by the base transport

The transport that sends the request may send it again by itself, with the same
credential. `net/http` does that for an idempotent request (`GET`, `HEAD`,
`OPTIONS`, `TRACE`, or one with an `Idempotency-Key` or `X-Idempotency-Key`
header, without a body or with `GetBody`) when a reused connection fails before
an answer. The upstream may already have handled it. This is so with a single
provider too.

To rule that out, give `Broker.Transport` a base with keep-alives off, at the
cost of a connection for every request:

```go
base := http.DefaultTransport.(*http.Transport).Clone()
base.DisableKeepAlives = true
client := &http.Client{Transport: broker.Transport("", "api", base)}
```

Over HTTP/2 `net/http` also resends what the server says it did not process.

## An exhausted pool

When every member is cooling down or has failed, `Attach` refuses with
`ErrPoolExhausted`. The error also matches `ErrUnavailable` and the errors of
the providers that failed during this call. A proxy typically answers 429 or
503. `Stats` says when each member can serve again.

## Lockout by a caller

Whoever can make the upstream answer 401 or 429 through a binding can rest its
members for everyone who uses that binding: a few requests are enough to keep a
pool exhausted. A binding with a single provider has no such lockout. Where
callers do not trust each other:

- give each workload its own binding and `Pool`, so that it rests only its own
  members;
- shorten the cooldown, or set it to 0 for 401 with `WithCooldown(401, 0)`, at
  the price of using a dead member again;
- do not use a pool for one refreshable account. A pool of one refuses for the
  whole cooldown after a 401, while a single provider asks for a new secret at
  once.

## State

Cooldowns and counts live in the `Pool`. Passing the same pool to `Replace`
keeps them; a new pool starts without. A pool belongs to the first tenant and
host list it is bound with: `New` and `Replace` refuse it under another with
`ErrInvalidBinding`, so to change the hosts, make a new pool. The order of the
hosts does not matter. A set that is refused, or that `Replace` cannot record,
ties no pool. If another broker takes a pool while `Replace` writes its record,
`Replace` fails and records a second event with the outcome `failure` and the
reason `pool_bound`.

`Stats`, `Observation.Member`, `Observation.Cooldown` and the `member` detail of
`credential.use` events show members by name, as does the replace event; where
long names would not fit there, it has `members_omitted`, their number, instead.
Names must not be secrets.

## Limits

- State is in memory, of one process. It is lost on restart, and several
  processes do not share it.
- `Retry-After` and other response headers are not read: cooldowns are fixed.
- A request that has picked its member is sent with it, even if another
  request's answer cools that member meanwhile.
- A provider that cannot refresh hands out the refused secret again after the
  cooldown.
- A scheme that fails refuses the request. It does not move on or cool the
  member, so `Ordered` picks it again.
- Callers of a binding can [lock each other out](#lockout-by-a-caller).
- A provider that does not return holds the request for up to `WithTimeout`
  before the next member is tried.
- The pool does not know that two members are the same account, and it does not
  weigh members or track quotas.
