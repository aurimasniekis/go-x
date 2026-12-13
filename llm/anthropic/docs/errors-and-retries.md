---
title: Errors and retries
weight: 40
summary: "How HTTP and stream failures map to core.Error kinds, Retry-After, ambiguous failures and the idle timeout."
---

Every failure is a `*core.Error` with the provider name (`WithName`), the HTTP status, the API's error type, a message scrubbed of your key, `RetryAfter` and `Executed`.

| API response | Kind |
| ------------ | ---- |
| 401, `authentication_error` | authentication |
| 403, `permission_error` | permission |
| 404, `not_found_error` | not_found |
| 413, `request_too_large` | context_length |
| 400 with "prompt is too long" and similar | context_length |
| other 400, `invalid_request_error` | invalid_request |
| 402, `billing_error` | quota_exhausted |
| 429, `rate_limit_error` | rate_limited |
| 529, 503, `overloaded_error` | overloaded |
| 504, 408, `timeout_error` | timeout |
| 500, `api_error`, other 5xx | upstream |

`Retry-After` is read as seconds or an HTTP date (relative to `WithClock`). An answer the server sent means it did not run the request, so `Executed` is false and `Retryable()` is true for transient kinds.

## Ambiguous failures

`Executed` is true when the request may have been processed: a connection that drops or times out after the request was sent, an error event in the middle of a stream, a stream cut short, an idle stream. Only a failed name lookup or connection attempt (and a context that was already done) leaves it false. `Retryable()` is false for these; repeating them can do the work twice, so a router must be told to.

## Streams

An error before any event (a rejected request, HTTP 401) is the first and only item of the stream. After that, an `error` event, a stream that ends without `message_stop`, a malformed event or an event larger than `WithMaxEventSize` ends it with an error. The API sends keep-alive pings, so a stream with no bytes (headers included: the timer starts before the request is sent) for `WithIdleTimeout` (five minutes by default) fails with a timeout. Cancel with the context or by leaving the loop; both close the connection.

## Retrying

This module never retries. Wrap clients in a router, or branch on the error yourself:

```go
var ce *core.Error
if errors.As(err, &ce) && ce.Retryable() {
    time.Sleep(ce.RetryAfter)
}
```
