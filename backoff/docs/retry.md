---
title: Retrying a call
weight: 10
summary: Retry a function with exponential backoff, stop on permanent errors, honor Retry-After, and test it without sleeping.
---

`backoff.Retry` calls a function until it returns `nil`, waiting longer after
each failure. Use it for calls that fail now and then and are safe to
repeat: sending a notification, publishing an event, reaching a service
that is starting up.

## Choose a policy

```go
p := backoff.Policy{
    Base:   500 * time.Millisecond, // wait after the first failure
    Max:    time.Minute,            // no wait is longer than this
    Factor: 2,                      // each wait doubles (the default)
    Jitter: 0.5,                    // subtract up to half of each wait at random
}
```

The zero `Policy` waits 1s, 2s, 4s and so on up to five minutes. Set
`Jitter` whenever many processes may fail at the same moment (a restarted
dependency, a shared rate limit): without it they all retry at the same
instants. With `Jitter: 1` ("full jitter") a wait lies anywhere between zero
and the exponential delay, which spreads load best; `0.5` keeps every wait
at least half of it.

`Retry` checks the policy with `Policy.Validate` and returns an error
wrapping `ErrInvalidPolicy` before its first call when a field is out of
range.

## Decide what to retry

Every error is retried unless marked:

- `backoff.Permanent(err)` stops at once. `Retry` returns `err` itself, so
  callers branch on it as usual. Use it for errors that the same request
  will hit again: validation failures, HTTP 4xx other than 408 and 429,
  missing credentials.
- `backoff.RetryAfter(err, d)` retries after exactly `d`, instead of the
  policy's delay and even above `Max`. Use it when the other side says when
  to come back, such as an HTTP `Retry-After` header or a rate-limit reply.

```go
err := backoff.Retry(ctx, p, func(ctx context.Context) error {
    resp, err := client.Do(req.WithContext(ctx))
    if err != nil {
        return err
    }
    defer resp.Body.Close()
    switch {
    case resp.StatusCode == http.StatusTooManyRequests:
        return backoff.RetryAfter(errRateLimited, parseRetryAfter(resp.Header))
    case resp.StatusCode >= 500:
        return fmt.Errorf("%w: %s", errServer, resp.Status)
    case resp.StatusCode >= 400:
        return backoff.Permanent(fmt.Errorf("%w: %s", errRejected, resp.Status))
    }
    return nil
})
```

## Stop

`Retry` stops at the first of:

| Stop | Returned error |
| ---- | -------------- |
| The function returns `nil` | `nil` |
| It returns a `Permanent` error | That error, without the mark |
| `WithMaxAttempts(n)` calls failed (default 10) | Wraps `ErrExhausted` and the last error |
| The context ends before a call, during a wait, or during a failed call | Wraps the context's cause and the last error |

`WithMaxAttempts(0)` removes the limit: give the context a deadline then,
or `Retry` may run for as long as the function keeps failing.

```go
switch {
case err == nil:
case errors.Is(err, backoff.ErrExhausted):
    // gave up; err also matches the last error of the function
case errors.Is(err, context.DeadlineExceeded):
    // ran out of time
case errors.Is(err, backoff.ErrWaitExceedsDeadline):
    // the server asked for a wait longer than the time left
case errors.Is(err, backoff.ErrInvalidPolicy):
    // the policy is wrong; the function was never called
case errors.Is(err, context.Canceled):
    // the caller gave up
default:
    // a permanent error from the function (without its mark)
}
```

## Bound server-requested delays

`RetryAfter` is trusted as given: a server that sends `Retry-After: 86400`
makes `Retry` wait a day. Bound parsed values before passing them, or set
`WithMaxRequestedDelay(d)`, which clamps any longer requested delay to `d`
(the policy's own delays are bounded by `Max`). Whatever the bound, when a
requested wait is longer than the time left before the context's deadline,
`Retry` returns at once an error wrapping `ErrWaitExceedsDeadline` and the
last error, instead of sleeping until the timeout.

## Observe retries

`WithOnRetry` runs after each failure that will be retried, before the wait,
with the failure count, the error and the wait:

```go
backoff.WithOnRetry(func(attempt int, err error, wait time.Duration) {
    logger.Warn("send failed, retrying", "attempt", attempt, "err", err, "wait", wait)
})
```

## Test without sleeping

`WithAfter` replaces the timer. It takes the signature of `time.After`, so
the `After` method of a fake clock fits, and so does a function that lets
every wait pass at once while recording it. `WithRand` fixes the jitter:

```go
var waits []time.Duration
err := backoff.Retry(t.Context(), p, fn,
    backoff.WithRand(func() float64 { return 0 }), // no jitter subtracted
    backoff.WithAfter(func(d time.Duration) <-chan time.Time {
        waits = append(waits, d)
        ch := make(chan time.Time, 1)
        ch <- time.Time{}
        return ch
    }),
)
```

For a stored schedule instead of a loop, see
[stored retry schedules](schedules.md).
