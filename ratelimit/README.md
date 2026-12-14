# ratelimit

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/ratelimit.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/ratelimit)

Keyed rate limiters for login, MFA, OAuth and webhook endpoints: an
in-memory token bucket and fixed window with bounded memory, a persistent
exponential backoff for credentials, IP keys (IPv6 by /64) and per-key
locks. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/ratelimit@latest
```

## Usage

Limit how fast each client calls an endpoint, with a cap on the total:

```go
limiter := ratelimit.NewBucket(5, 10, ratelimit.WithCeiling(200, 400))

if ok, retryAfter := limiter.Allow(ratelimit.IPKey(r.RemoteAddr)); !ok {
    w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
    http.Error(w, "too many requests", http.StatusTooManyRequests)
    return
}
```

Throttle password guessing per account and per network, persistently:

```go
throttle := ratelimit.NewBackoff(store) // your BackoffStore, or ratelimit.NewMemoryStore()
keys := []string{"acct:" + accountID, "ip:" + ratelimit.IPKey(clientAddr)}

attempt, err := throttle.Attempt(ctx, keys...) // recorded before the check
if err != nil {
    return err // the attempt is refused: fail closed
}
if !attempt.Allowed {
    return tooManyAttempts(attempt.RetryAfter)
}
if !passwordMatches(password) {
    _ = attempt.Fail(ctx)
    return errWrongPassword
}
return attempt.Succeed(ctx, keys[0]) // reset the account key only
```

## Behaviour

- **Bucket**: each key starts full with `burst` tokens and refills at
  `rate` per second. `Reserve` returns a refund function for counting
  only failures. `WithCeiling` adds a bucket shared by every key.
- **Next token and pause**: `Bucket.ReadyAt(key)` returns when the
  next token is ready without taking it; `Bucket.Pause(key, d)` blocks a
  key for a server-given duration (it only ever extends, and a paused key is
  never swept).
- **Window**: `limit` requests per `period` per key, counted from the
  key's first request in the period.
- **Bounded memory**: `Bucket` and `Window` track at most
  `WithMaxKeys` keys (default 100 000). When full they drop entries that
  hold no information, at most once a second, and otherwise put new keys in
  one shared overflow entry. A flood of new keys never resets a key that is
  being limited.
- **Backoff**: by default three free failures, then 1 s, 2 s, 4 s, ...
  capped at 15 min; a key is forgotten 24 h after its last failure.
  `Attempt` records each attempt as pending before the credential is
  checked, so parallel guesses, from one process or many, get no more
  tries than sequential ones.
- **Atomic store**: state lives in a `BackoffStore` you implement
  (`Get`, `Update`, `Reset`); `Update` is one atomic change, a
  single SQL upsert. `MemoryStore` is included and
  `ratelimittest.TestBackoffStore` checks your implementation.
- **Transactions**: a store that also implements `TxStore` (the same
  methods taking a `Querier` such as a `*sql.Tx`) lets
  `Backoff.FailTx`, `ResetTx`, `BlockedTx` and
  `BackoffAttempt.FailTx`/`SucceedTx` commit or roll back with your
  transaction; otherwise they return `ErrTxUnsupported`.
  `ratelimittest.TestBackoffTxStore` checks it.
- **Fail closed**: `Backoff.Attempt` refuses and `Backoff.Blocked`
  reports blocked when the store fails, and the zero `Bucket` and
  `Window` refuse everything.
- **IP keys**: `IPKey` accepts addresses with or without a port, unmaps
  IPv4-mapped IPv6, drops zones and keys IPv6 by /64. Invalid input gives
  `""`. It never reads forwarding headers.
- **No secrets in errors**: errors never contain keys, which may be
  account names or addresses.
- **Panics**: only for invalid constructor arguments and options, as
  documented.

## Guides

The guides in [the module's docs section](https://aurimasniekis.github.io/go-x/modules/ratelimit/)
cover limiting endpoints (bucket or window, Retry-After, ceilings, reserve
and refund), throttling logins (keys, attempts, resets), implementing a
`BackoffStore` (schema, the atomic update, cleanup, conformance tests) and
the threat model.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
