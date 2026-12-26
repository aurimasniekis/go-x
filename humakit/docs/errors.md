---
title: Errors
weight: 10
summary: Return apperr errors from huma handlers as problem+json, and make huma's own errors match.
---


Handlers return [`humakit.Problem(err)`](../problem.go). It builds a
`*ProblemError`, a huma `StatusError` that renders as `application/problem+json`:

```json
{"type":"about:blank","title":"Unauthorized","status":401,"code":"mfa_required","detail":"complete MFA"}
```

- The code, message and field errors of the `*apperr.Error` in the chain are
  kept; status comes from `apperr.HTTPStatus` (`reauth_required` and
  `mfa_required` are 401, `precondition_failed` is 412,
  `precondition_required` is 428).
- Any other error becomes a generic 500 `internal error`; the cause is
  never shown. `Problem` does not log, so log the cause in the handler.
- `Retry-After` (whole seconds, rounded up) is sent when the error has a
  `RetryAfter`, and responses carry `Cache-Control: no-store`.
- An error that already is a `*ProblemError` is returned unchanged.

## Extension members

RFC 9457 lets a problem carry further members. Add them to one problem with
[`SetExtension`](../extensions.go) before returning it:

```go
p := humakit.Problem(err)
if err := p.SetExtension("request_id", requestID); err != nil {
    log.Error("extension member", "error", err)
}
return nil, p
```

```json
{"type":"about:blank","title":"Not Found","status":404,"code":"not_found","detail":"no such order","request_id":"req-42"}
```

- Members are top-level, next to the standard ones. The names `type`, `title`,
  `status`, `detail`, `instance`, `code`, `errors` and `$schema` (in any
  letter case) and the empty name are refused with `ErrExtensionName`, so an
  extension never overrides them.
- The value is encoded when it is set; a value that cannot be encoded is
  returned as an error and nothing is added.
- Field errors are already the `errors` member: put them in
  `apperr.Error.Fields`.
- `Retry-After` comes from `apperr.Error.RetryAfter`; add a member as well
  if clients read the hint from the body.
- Read a member of a decoded problem with `Extension`.
- Members are written in JSON only, not in other formats such as CBOR.
- Writing them needs Go's default `encoding/json` implementation (not
  `GOEXPERIMENT=nojsonv2`).

Huma's own errors, such as validation failures, do not go through your
handler, so they carry no extension members.

### In the OpenAPI document

Describe the members with a struct and declare them once at start-up, after
`Install`:

```go
type problemExtensions struct {
    RequestID         string `json:"request_id" doc:"Identifier to quote in a report"`
    RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}

err := humakit.DocumentExtensions[problemExtensions](api)
```

Every declared member is optional in the schema. Declare each member you
send: huma's object schemas do not allow undeclared properties.

## Huma's own errors

Request validation, unknown fields and body-size errors are raised by huma
itself. Call `humakit.Install()` to make them use the same shape: the code
comes from `apperr.CodeForStatus`, validation details become `errors`
entries (`field` is the huma location such as `body.name`), and 5xx messages
are replaced by a generic one.

`Install` sets huma's package-level `NewError`: huma has no per-API hook,
so it affects every huma API in the process. Call it at start-up, before
creating the API and serving: the first call writes a variable that huma reads
without synchronization. Later calls, also concurrent ones, only replace the
configuration, and the last one wins. `Install` does not reassert itself if
the application replaces `huma.NewError` afterwards. To use a problem type base URI or
a custom status mapping, pass `humakit.WithProblemWriter(&apperr.ProblemWriter{...})`
(only its type, status and retry settings apply).
