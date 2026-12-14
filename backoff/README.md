# backoff

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/backoff.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/backoff)

Exponential retry backoff with jitter and a cap: a delay policy for code
that stores its retry schedule (outbox relays, job tables, notifiers), and
a context-aware `Retry` loop with permanent errors and server-requested
delays. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/backoff@latest
```

## Usage

Retry a call until it succeeds, a permanent error comes back, the context
ends or the attempts run out:

```go
p := backoff.Policy{Base: time.Second, Max: time.Minute, Jitter: 0.5}

err := backoff.Retry(ctx, p, func(ctx context.Context) error {
    resp, err := send(ctx)
    switch {
    case err != nil:
        return err                                   // retried
    case resp.StatusCode == http.StatusTooManyRequests:
        return backoff.RetryAfter(errLimited, retryAfter(resp))
    case resp.StatusCode >= 400 && resp.StatusCode < 500:
        return backoff.Permanent(errRejected)        // not retried
    }
    return nil
}, backoff.WithMaxAttempts(5))
```

Compute the next attempt of a stored retry schedule:

```go
row.Attempts++                                       // failures so far
row.NextAttemptAt = now.Add(p.Delay(row.Attempts, nil))
```

## Behavior

- **Schedule**: after the n-th consecutive failure the delay is
  `min(Base * Factor^(n-1), Max)`; jitter then subtracts a random part of
  up to `Jitter` of it, so the delay lies in `[d*(1-Jitter), d]` and never
  exceeds `Max`. Jitter 0.5 is "equal jitter", 1 is "full jitter".
  Set `JitterMode: backoff.JitterSymmetric` to spread the delay both ways
  instead, into `[d*(1-Jitter), d*(1+Jitter)]` cut off at `Max` (Jitter 0.5
  gives 0.5d to 1.5d, like `d * (0.5 + r)`).
- **Zero values**: the zero `Policy` waits 1s, 2s, 4s, … up to 5m, without
  jitter. Zero fields take `DefaultBase`, `DefaultMax` and
  `DefaultFactor`; a zero `Jitter` means none. `Retry` makes at most
  `DefaultMaxAttempts` (10) calls unless `WithMaxAttempts` says otherwise.
- **Errors**: `Retry` returns `nil` on success; the error itself for a
  `Permanent` one; `ErrExhausted` wrapped with the last error when the
  attempts run out; the context's cause wrapped with the last error when
  the context ends; `ErrInvalidPolicy` when `Policy.Validate` rejects the
  policy. `RetryAfter` sets the next wait itself, above `Max` if need be; bound a
  server's value with `WithMaxRequestedDelay`. A requested wait longer than
  the time left before the deadline returns `ErrWaitExceedsDeadline`, wrapped
  with the last error, at once.
- **Tests**: `WithAfter` takes any `func(time.Duration) <-chan time.Time`,
  such as a fake clock's `After`, and `WithRand` fixes the jitter, so runs
  are deterministic without sleeping.
- **Concurrency**: a `Policy` is a plain value; `Retry` keeps no state and
  is safe for concurrent use when the functions passed to it are.

Guides: [retrying a call](docs/retry.md) and
[stored retry schedules](docs/schedules.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
