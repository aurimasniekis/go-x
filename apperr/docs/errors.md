---
title: Defining and classifying errors
weight: 10
summary: "How to choose codes, write safe messages, wrap causes, validate input and map errors to CLI or MCP results with CodeOf."
---

An [`Error`](../apperr.go) carries four things: a stable `Code`, a
`Message` clients may see, per-field problems in `Fields`, and the
wrapped cause `Err`, which only logs see. Every transport reads the same
error, so a not-found widget is a 404 over HTTP, a not-found exit message on
the command line and a `not_found` tool error over MCP.

## Choose a code

Use the built-in codes where they fit:

| Code | Constant | HTTP | Use it when |
| ---- | -------- | ---- | ----------- |
| `validation_failed` | `CodeInvalid` | 422 | the request or a field is invalid |
| `not_found` | `CodeNotFound` | 404 | the resource does not exist, or the caller may not know it does |
| `already_exists` | `CodeAlreadyExists` | 409 | a create collides with an existing identity |
| `conflict` | `CodeConflict` | 409 | the request conflicts with the current state |
| `precondition_failed` | `CodePrecondition` | 412 | an If-Match version or similar precondition is stale |
| `precondition_required` | `CodePreconditionRequired` | 428 | a write must state a precondition and did not |
| `unauthenticated` | `CodeUnauthenticated` | 401 | credentials are missing or invalid |
| `reauth_required` | `CodeReauthRequired` | 401 | the caller must prove a recent authentication again before this action |
| `mfa_required` | `CodeMFARequired` | 401 | the action needs multi-factor authentication that is not complete |
| `forbidden` | `CodeForbidden` | 403 | the caller is known but not allowed |
| `rate_limited` | `CodeRateLimited` | 429 | the caller must slow down |
| `too_large` | `CodeTooLarge` | 413 | a request body or upload exceeds a size limit |
| `unavailable` | `CodeUnavailable` | 503 | a dependency is down; retrying later may work |
| `canceled` | `CodeCanceled` | 499 | the caller gave up |
| `deadline_exceeded` | `CodeDeadlineExceeded` | 504 | the work ran out of time |
| `internal_error` | `CodeInternal` | 500 | anything unexpected |

For a condition clients must tell apart from these, define a code of your
own. Codes are part of your API: once published, a code's meaning never
changes.

```go
const CodeQuotaExceeded apperr.Code = "quota_exceeded"

err := apperr.New(CodeQuotaExceeded, "storage quota exceeded")
```

Map it to an HTTP status with `ProblemWriter.Status` (see
[HTTP problem responses](http.md)); without a mapping it is a 400, except that a code equal to the snake-case
text of a 4xx status (`gone`, `locked`, `payment_required`) maps to that
status. `CodeForStatus` and `HTTPStatus` do not round-trip exactly: 400 comes
back as 422, and 5xx statuses other than 503 and 504 as 500.

## Write safe messages

The message is shown to clients. Put in it what the caller can act on, and
nothing else: no secrets, submitted passwords or tokens, SQL, file paths,
host names or stack traces. Put the details in the cause instead:

```go
if err != nil {
    return apperr.Wrap(apperr.CodeUnavailable, err, "storage is unavailable, retry shortly")
}
```

`Error()` returns "message: cause" for logs, `errors.Is` and
`errors.As` see through to the cause, and problem documents carry only the
message. The message reaches clients, so never put the cause in it
(`Wrap(CodeInternal, err, "query failed: %v", err)` leaks it); `CodeOf`
follows `Unwrap` methods only, not a custom `As` method.

Set `RetryAfter` when the caller should wait before retrying, with
`WithRetryAfter`:

```go
return apperr.New(apperr.CodeRateLimited, "too many sign-in attempts").
    WithRetryAfter(30 * time.Second)
```

`WithRetryAfter` returns a copy and never changes the error it is called
on, so you can declare an error once and set the delay per request:

```go
var errSignInThrottled = apperr.New(apperr.CodeRateLimited, "too many sign-in attempts")

// in the handler
return errSignInThrottled.WithRetryAfter(wait)
```

## Classify with CodeOf

[`CodeOf`](../apperr.go) works on any error:

- the code of the outermost `*Error` in the chain that has one, so
  `Wrap(CodeUnavailable, notFoundErr, ...)` is `unavailable`;
- an `*Error` with an empty code adds context without classifying, and
  `CodeOf` looks further in;
- `canceled` for `context.Canceled` and `deadline_exceeded` for
  `context.DeadlineExceeded`;
- `internal_error` for every other error, and `""` for nil.

Branch on the code with `CodeOf`, or with `errors.Is` and the sentinel
for that code (`ErrNotFound`, `ErrConflict`, `ErrReauthRequired`, one per
built-in code):

```go
if errors.Is(err, apperr.ErrNotFound) {
    // create it
}
```

`errors.Is` compares only the code, so it matches any `*Error` with that
code whatever its message, fields or cause, and it also matches when a
matching error is wrapped deeper in the chain. `CodeOf` reports only the
outermost classification. Use a switch to branch on several codes:

```go
switch apperr.CodeOf(err) {
case apperr.CodeNotFound:
    // create it
case apperr.CodeConflict, apperr.CodePrecondition:
    // re-read and retry
}
```

## Validate input

[`Validation`](../validation.go) collects every problem, so a client can
fix them all in one round trip:

```go
var v apperr.Validation
v.Check(in.Name != "", "name", "is required")
if v.Check(in.Port != 0, "port", "is required") {
    v.Check(in.Port < 65536, "port", "must be below 65536")
}
return v.Err() // nil, or validation_failed with every problem in Fields
```

`Check` returns whether the check passed, so dependent checks can be
skipped. Field names are whatever your clients use to address input, such
as `spec.ports[0]`; an empty field means the input as a whole.

## Other transports

The same code drives every surface:

- **CLI**: print the message, not `Error()`, which includes the cause and
  may hold internal details (a CLI that prints `err.Error()` itself shows
  the cause to its user, which is fine only for a trusted operator), and
  choose an exit status from the code.
- **MCP**: `ProblemWriter.Problem(err).Envelope()` gives the
  `{"error":{"code","message","details"}}` shape tool results commonly use.
- **Logs**: log `err` itself; `Error()` includes the cause.
