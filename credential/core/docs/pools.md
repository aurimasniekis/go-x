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

A longer cooldown is never cut by a shorter one. After a 401 the member's
provider gets the refused version as `stale` the next time the member is
picked, as for a single provider; a 401 for a version that has been replaced
since does not cool the member.

**Nothing is sent again.** The 401 or 429 is the answer to that request, also
through `Broker.Transport`, which retries a 401 only for bindings with a single
provider. The next request takes another member.

A provider failure is different: nothing has been sent, so the same `Attach`
goes on to another member.

## An exhausted pool

When every member is cooling down or has failed, `Attach` refuses with
`ErrPoolExhausted`. The error also matches `ErrUnavailable` and the errors of
the providers that failed during this call. A proxy typically answers 429 or
503. `Stats` says when each member can serve again.

## State

Cooldowns and counts live in the `Pool`. Passing the same pool to `Replace`
keeps them; a new pool starts without. A pool belongs to the first tenant and
host list it is bound with: `New` and `Replace` refuse it under another with
`ErrInvalidBinding`, so to change the hosts, make a new pool. The order of the
hosts does not matter.

`Stats`, `Observation.Member`, `Observation.Cooldown` and the `member` detail of
`credential.use` events show members by name. Names must not be secrets.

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
- Whoever can make the upstream answer 401 or 429 through a binding can rest
  its members for everyone who uses that binding.
- A provider that does not return holds the request for up to `WithTimeout`
  before the next member is tried.
- The pool does not know that two members are the same account, and it does not
  weigh members or track quotas.
