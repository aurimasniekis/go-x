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

## Huma's own errors

Request validation, unknown fields and body-size errors are raised by huma
itself. Call `humakit.Install()` to make them use the same shape: the code
comes from `apperr.CodeForStatus`, validation details become `errors`
entries (`field` is the huma location such as `body.name`), and 5xx messages
are replaced by a generic one.

`Install` sets huma's package-level `NewError`: huma has no per-API hook,
so it affects every huma API in the process. Call it once at start-up, before
creating the API, and never while serving. To use a problem type base URI or
a custom status mapping, pass `humakit.WithProblemWriter(&apperr.ProblemWriter{...})`
(only its type, status and retry settings apply).
