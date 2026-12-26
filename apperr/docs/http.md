---
title: HTTP problem responses
weight: 20
summary: "How to answer HTTP requests with RFC 9457 problem+json or the error envelope, map custom codes, send Retry-After, log 5xx causes and read problems as a client."
---

[`ProblemWriter`](../writer.go) turns any error into an RFC 9457 problem
document and writes it:

```go
pw := &apperr.ProblemWriter{
    TypeBase:   "https://example.com/errors#",
    RetryAfter: time.Second,
    Logger:     logger,
}

func (s *Server) getWidget(w http.ResponseWriter, r *http.Request) {
    widget, err := s.widgets.Get(r.Context(), r.PathValue("id"))
    if err != nil {
        _ = pw.Write(w, r, err)
        return
    }
    // ...
}
```

The zero `ProblemWriter` works too, and `apperr.WriteProblem(w, r, err)`
is a shortcut for it.

## The document

```json
{
  "type": "https://example.com/errors#validation_failed",
  "title": "Unprocessable Entity",
  "status": 422,
  "detail": "name: is required (and 1 more problem)",
  "code": "validation_failed",
  "errors": [
    {"field": "name", "message": "is required"},
    {"field": "port", "message": "must be below 65536"}
  ]
}
```

- `type` is `TypeBase` followed by the code, or `about:blank` without a
  `TypeBase`. Point `TypeBase` at a page that documents every code.
- `title` is the status's reason phrase; `detail` is the error's message.
- `code` and `errors` are extension members: the stable code and the
  field problems.
- Responses are `application/problem+json` with `Cache-Control: no-store`
  and `X-Content-Type-Options: nosniff`.

An error that is not an `*apperr.Error` becomes a 500 with the detail
"internal error" (499 "request canceled" and 504 "deadline exceeded" for
context errors): internal error text never reaches the client.

To add members such as `instance` or a request ID, build the problem,
change it, and write it yourself:

```go
p := pw.Problem(err)
p.Instance = r.URL.Path
p.Extensions = map[string]any{"request_id": requestID(r.Context())}
_ = p.Write(w)
```

## Map your own codes

`HTTPStatus` knows the built-in codes and sends 400 for any other code.
Map yours with `Status`; returning 0 falls back to the default:

```go
pw := &apperr.ProblemWriter{
    Status: func(c apperr.Code) int {
        switch c {
        case CodeReauthRequired:
            return http.StatusUnauthorized
        case CodePaymentRequired:
            return http.StatusPaymentRequired
        }
        return 0
    },
}
```

## Retry-After

A response whose error sets `RetryAfter` carries a `Retry-After` header
in whole seconds, rounded up. `ProblemWriter.RetryAfter` is the default for
429 and 503 responses whose error sets none; zero sends no header.

Set the delay on one error with [`Error.WithRetryAfter`](../apperr.go),
which returns a copy:

```go
err := apperr.New(apperr.CodeRateLimited, "slow down").WithRetryAfter(30 * time.Second)
_ = apperr.WriteProblem(w, r, err) // 429 with Retry-After: 30
```

## Logging

With a `Logger`, `Write` logs one "request failed" record for every 5xx
response, at ERROR level, with `code`, `status`, `method`, `path` and
`error` (the full error text, cause included). Two codes log lower so that
a client going away does not look like a server failure: `canceled` at
DEBUG and `deadline_exceeded` at WARN. A canceled request is logged even
though its status is below 500. Other client errors are not logged. Without a
logger nothing is logged.

## The error envelope

Some APIs answer with `{"error":{...}}` instead of a problem document.
Set `Envelope`:

```go
pw := &apperr.ProblemWriter{Envelope: true}
```

```json
{"error":{"code":"validation_failed","message":"email: is not an email address","details":{"fields":[{"field":"email","message":"is not an email address"}]}}}
```

The body is `application/json`; the status and headers are the same.
`details` holds the field problems under `fields` and any `Extensions`.
`Problem.Envelope` returns the same value for other transports, such as
MCP tool results.

## HTTP frameworks

Frameworks that report their own errors (request validation, unknown
routes) give a status and a message. Classify them with `CodeForStatus`,
which returns the built-in code for a status or the snake-case reason
phrase, such as `method_not_allowed`:

```go
err := apperr.New(apperr.CodeForStatus(status), "%s", msg)
```

## Reading problems as a client

[`Problem`](../problem.go) decodes any problem document. Decoding is
lenient, as RFC 9457 asks: a member with the wrong type is ignored and
unknown members land in `Extensions`. `Err` turns it back into an
`*apperr.Error`, taking the code from `code` or, when absent, from the
status:

```go
if resp.StatusCode >= 400 {
    var p apperr.Problem
    if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
        p = apperr.Problem{Status: resp.StatusCode}
    }
    return p.Err()
}
```

Limit how much of the body you read, for example by decoding from
`io.LimitReader(resp.Body, 1<<20)`: a problem document comes from the
network and can be any size.
