---
title: Errors, streaming and compatible servers
weight: 30
summary: "How HTTP and stream failures are classified, which failures are ambiguous, and how to point the client at local servers and gateways."
---

## Errors

Every failure is a `*core.Error` (check with `errors.Is(err, core.ErrX)`,
read details with `errors.As`), except a rejected request, which is a
`*core.LossError`.

| Source | Kind |
| ------ | ---- |
| Bad `core.Request`, bad option (`ErrInvalidOption`) | invalid_request |
| Key function fails | authentication (request not sent) |
| HTTP status | `core.KindForStatus`, refined below |
| code `context_length_exceeded` or a context-length message | context_length |
| code `insufficient_quota` | quota_exhausted |
| code `rate_limit_exceeded` | rate_limited |
| code `model_not_found` | not_found |
| code `invalid_prompt`, `content_policy_violation` | content_filter |
| Connection refused, DNS failure | network, `Executed` false |
| Context canceled or deadline passed | canceled or timeout |
| Failed response, broken or cut-off stream | upstream, network or protocol, `Executed` true |

`Error.Type` is the API's own code or type. `RetryAfter` comes from the
`Retry-After` header (seconds or an HTTP date, relative to `WithClock`) or
`Retry-After-Ms`. Messages are scrubbed of the API key.

`Executed` marks failures after the request may have been processed: a
timeout, a stream that broke after the server accepted the request, a
`failed` response. `Error.Retryable` is false for them; repeating them
could repeat work, so only retry them if the call is idempotent.

## Streaming failures

A failure before the first event (HTTP 401, a bad request, a rejected
loss) is the first and only item of the sequence. After events were
yielded, a `response.failed` event, an `error` event, a broken connection
or a stream that ends without `response.completed`/`response.incomplete` is
the last item, so `core.Collect` returns the partial reply with the error.
An event larger than `WithMaxEventSize` (default 16 MiB) is a protocol
error. The client sets no idle timeout; use a context deadline or a
`http.Client` transport with response-header and keep-alive limits.

`response.incomplete` ends the stream normally with stop reason
`max_tokens` (reason `max_output_tokens`) or `content_filter`.

## Rate limits

`x-ratelimit-*` headers are parsed into `Response.RateLimits` and the start
event's `RateLimits`. Reset values are durations; the clock from
`WithClock` turns them into times.

## Compatible servers and gateways

```go
local := openairesponses.New(
    openairesponses.WithBaseURL("http://localhost:8000/v1"),
    openairesponses.WithName("local"),
)
gateway := openairesponses.New(
    openairesponses.WithBaseURL("https://gateway.example.com/v1"),
    openairesponses.WithKeyFunc(vaultKey),
    openairesponses.WithHeaders(http.Header{"X-Team": {"research"}}),
)
```

Without a key no `Authorization` header is sent, which suits local servers.
Servers differ in what they support: a missing feature usually comes back
as an HTTP 400 and is reported as invalid_request; unknown output items
are kept as sealed parts rather than failing. The client does not follow
redirects and applies no network policy (private addresses are allowed);
that belongs to the application or a custom `http.Client`.
