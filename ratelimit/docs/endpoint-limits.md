---
title: Limiting endpoints
weight: 10
summary: "Choose between a token bucket and a fixed window, pick keys, answer with Retry-After, cap the total with a ceiling and count only failures with reserve and refund."
---

`Bucket` and `Window` protect endpoints that are cheap to call and
expensive to serve, or that attackers like to hammer: login and MFA forms,
password-reset and sign-up mail, OAuth token and registration endpoints,
webhooks. They keep their state in memory, so they are per process and
start empty after a restart. For credential guessing, which must survive
restarts, use the persistent backoff (see the login throttling guide).

## Bucket or window

| You want | Use |
| -------- | --- |
| a smooth rate with short bursts ("5 per second, up to 10 at once") | `NewBucket(5, 10)` |
| a quota users can read in a message ("3 codes per 15 minutes") | `NewWindow(3, 15*time.Minute)` |
| a cap on the whole endpoint as well as per client | `NewBucket(..., WithCeiling(rate, burst))` |
| to count only failed attempts | `Bucket.Reserve` and refund on success |

A window lets a client use its whole quota at the end of one period and
again at the start of the next, so up to twice the limit can arrive in a
short time. A bucket never allows more than its burst at once. Prefer the
bucket unless the quota has to be explained to people.

## Keys

The key decides who shares a limit. Prefix keys with what they are, so
that limits for different things never collide:

```go
limiter.Allow("ip:" + ratelimit.IPKey(r.RemoteAddr))
limiter.Allow("client:" + clientID)
limiter.Allow("mail:" + strings.ToLower(email))
```

`IPKey` keys IPv4 addresses as they are and IPv6 addresses by their /64
network, because one client usually controls a whole /64 and would
otherwise switch addresses to escape the limit. It accepts
`Request.RemoteAddr` directly. It does not read `X-Forwarded-For`: behind
a proxy, pass the client address your proxy setup has established, never
a header the client can set. Unparseable input gives `""`, so all of it
shares one limit; reject it earlier if that matters.

Use `IPKeyMask` for other prefix lengths, for example a /24 for IPv4
when abuse comes from whole ranges: `IPKeyMask(addr, 24, 48)`.

## Answering a refused request

`Allow` returns how long until the request would succeed. Round it up
to whole seconds for `Retry-After`:

```go
ok, retryAfter := limiter.Allow(key)
if !ok {
    w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
    http.Error(w, "too many requests", http.StatusTooManyRequests)
    return
}
```

`ratelimit.Forever` means the request can never succeed: `AllowN` with
more tokens than the burst, or a bucket created with rate 0 that has run
out. Answer those without a `Retry-After` header.

## A ceiling for the whole endpoint

Per-key limits do not stop many keys from overwhelming an endpoint
together. `WithCeiling` adds one bucket that every request also draws
from:

```go
// 1 per second per network, bursts of 5; 50 per second in total.
limiter := ratelimit.NewBucket(1, 5, ratelimit.WithCeiling(50, 100))
```

A request must pass both. When the ceiling refuses it, nothing is taken
from the key either, and the returned wait is the longer of the two.

## Counting only failures

Some limits should only count failed attempts, for example a code check
where correct codes must always go through. Reserve a token before the
attempt and refund it when the attempt succeeds:

```go
refund, retryAfter, ok := limiter.Reserve("acct:" + accountID)
if !ok {
    return tooMany(retryAfter)
}
if codeIsValid {
    refund()
}
```

Refund is safe to call more than once (only the first call counts) and
never fills a bucket past its burst.

## When is the next token ready, and obeying a server

`Bucket.ReadyAt(key)` returns the time at which one token will be
available, without taking it: the current time if one is available now,
and `false` if that never happens (a rate of 0 with no token left). Use it
to schedule work instead of polling `Allow`.

`Bucket.Pause(key, d)` blocks a key for `d` from now, whatever tokens it
holds. Use it when the other side tells you how long to wait (a
`Retry-After` on a 429): the next `Allow` returns the remaining pause as its
retry-after and `ReadyAt` reports its end. A pause only extends (a shorter
or zero `d` changes nothing), tokens keep refilling during it, and a paused
key is never swept, so it survives a flood of new keys. If the bucket is
already full of keys and the paused key is new, the pause goes on the shared
overflow entry.

```go
if resp.StatusCode == http.StatusTooManyRequests {
    send.Pause(chatKey, retryAfter(resp))
}
if at, ok := send.ReadyAt(chatKey); ok {
    time.AfterFunc(time.Until(at), flush)
}
```

## Memory under a flood of keys

Each tracked key costs about 100 bytes plus the key. `WithMaxKeys` (default
100 000) bounds how many are tracked. When the map is full, a new key
first triggers a sweep (at most once a second) that drops entries holding
no information: full buckets and expired windows. If nothing can be
dropped, the new key shares one overflow entry with every other untracked
key.

This means a flood of fresh keys cannot reset the limit of a key that is
already being limited, and cannot grow memory. The cost is that during
such a flood new, legitimate clients share the overflow entry's limit and
are likely refused: the limiter fails closed. Size `WithMaxKeys` for the
number of distinct clients you expect within one refill period.

## Tests

Pass a fake clock with `WithClock` and advance it instead of sleeping:

```go
now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
limiter := ratelimit.NewBucket(1, 1, ratelimit.WithClock(func() time.Time { return now }))
limiter.Allow("k")
now = now.Add(time.Second)
```

Guard the variable with a mutex if the clock is read from several
goroutines.
