# apperr

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/apperr.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/apperr)

Typed application errors with stable codes, safe messages and field errors,
mapped to HTTP statuses and RFC 9457 problem+json. HTTP, CLI and MCP layers
classify errors the same way. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/apperr@latest
```

## Usage

Return an `*apperr.Error` from the service layer. Its message is what
clients see; the wrapped cause is for logs only:

```go
row, err := db.QueryWidget(ctx, id)
if errors.Is(err, sql.ErrNoRows) {
    return apperr.Wrap(apperr.CodeNotFound, err, "widget %s does not exist", id)
}
```

Collect input problems before failing:

```go
var v apperr.Validation
v.Check(in.Name != "", "name", "is required")
v.Check(in.Port > 0, "port", "must be positive")
if err := v.Err(); err != nil {
    return err // validation_failed, with every field in Fields
}
```

Tell the client when to retry; `WithRetryAfter` returns a copy, sent as the
`Retry-After` header:

```go
return apperr.New(apperr.CodeRateLimited, "slow down").WithRetryAfter(30 * time.Second)
```

Classify any error with `CodeOf` and answer HTTP requests with a problem
document:

```go
pw := &apperr.ProblemWriter{
    TypeBase: "https://example.com/errors#",
    Logger:   logger, // logs the cause of every 5xx
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
    if err := s.do(r); err != nil {
        _ = pw.Write(w, r, err)
    }
}
```

```json
{"type":"https://example.com/errors#not_found","title":"Not Found","status":404,"detail":"widget w-7 does not exist","code":"not_found"}
```

## Behavior

- **Codes**: `validation_failed` (422), `not_found` (404), `already_exists`
  and `conflict` (409), `precondition_failed` (412),
  `precondition_required` (428), `unauthenticated`, `reauth_required`
  and `mfa_required` (401), `forbidden` (403), `rate_limited` (429), `too_large` (413), `unavailable` (503), `canceled` (499),
  `deadline_exceeded` (504) and `internal_error` (500). Codes of your own
  map to 400 (or to the 4xx status whose snake-case text they equal, such as
  `gone`) unless `ProblemWriter.Status` says otherwise, and that function must
  return 400 to 599 or 0.
- **Classification**: `CodeOf` returns the code of the outermost
  `*apperr.Error` in the chain, `canceled` and `deadline_exceeded` for
  context errors, and `internal_error` for anything else.
- **Matching**: `errors.Is(err, apperr.ErrNotFound)` is true for any
  `*apperr.Error` with that code; there is one `Err…` sentinel per
  built-in code. Only the code is compared.
- **Nothing leaks**: an error that is not an `*apperr.Error` becomes a
  generic 500 problem; the cause of a 5xx response goes to the logger only (at ERROR, except
  `canceled` at DEBUG and `deadline_exceeded` at WARN).
- **Problem documents**: `type`, `title`, `status`, `detail`, `instance`
  plus the extension members `code` and `errors` (field problems) and any
  `Extensions`. Responses carry `Cache-Control: no-store`,
  `X-Content-Type-Options: nosniff` and, for retryable errors,
  `Retry-After`. Decoding is lenient, as RFC 9457 asks.
- **Envelope**: `ProblemWriter{Envelope: true}` sends
  `{"error":{"code":...,"message":...,"details":...}}` instead.
- **Zero values**: the zero `Validation` and `ProblemWriter` are ready to
  use. A `ProblemWriter` is safe for concurrent use; a `Validation` is not.

Guides: [defining and classifying errors](docs/errors.md) and
[HTTP problem responses](docs/http.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
