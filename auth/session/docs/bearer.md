---
title: Bearer sessions and scopes
weight: 60
summary: "Sessions for clients without cookies: BearerMiddleware, caller-defined revocation scopes, WithCheck for key generations, and cut-over notes."
---

Native apps, embedded web views and API clients often cannot use the
session cookie. They send the session token in an
`Authorization: Bearer` header instead. The same `Manager` serves them.

```go
mux.Handle("/app-api/", m.BearerMiddleware(session.BearerConfig{Prefix: "acme_s_"})(api))
```

`Manager.Create` returns the token; hand the client `Prefix + token`. The
prefix is optional and only helps secret scanners recognize leaks.

## Behaviour

- No `Authorization: Bearer` header: the handler runs without a session.
  The scheme is case-insensitive and any number of spaces may follow it
  (RFC 9110, RFC 7235).
- A bearer credential that is empty ("Bearer" alone), lacks the prefix or
  is refused: 401 with `WWW-Authenticate: Bearer error="invalid_token"`, the handler is not
  called. A store error: 500. Override with `BearerConfig.OnError`.
  Tokens never appear in responses, errors or the audit hook.
- No Origin or CSRF checks: browsers do not attach the header on their
  own. Do not mount the middleware on routes that also accept the
  session cookie.

## Revocation scopes

Give a session an application-defined scope when it is created:

```go
token, _, err := m.Create(ctx, session.CreateInput{
    UserID: "tg:42", Scope: linkID, Data: map[string]string{"keygen": gen},
})
n, err := m.RevokeScope(ctx, linkID, "link revoked") // all sessions of the link
```

`RevokeScope` needs a store that implements `session.ScopeStore` (it
returns `ErrScopeUnsupported` otherwise); keep a `scope` column and index
it. Streams watching a session of that scope are signaled
([streams](streams.md)).

## Rules the store cannot express

`WithCheck` runs on every `Authenticate`, `Validate` and `Rotate`, after
the built-in checks and before the use is recorded:

```go
session.WithCheck(func(ctx context.Context, s session.Session) error {
    if s.Data["keygen"] != currentKeyGeneration() {
        return session.ErrUnauthorized // all sessions of an old signing key end
    }
    return nil
})
```

Returning `ErrUnauthorized` refuses the token (audit reason `check`); any
other error is "could not check" and returned wrapped, so answer it with a
server error. Keep the function fast: it runs per request.

## Moving an existing application over

- Session tokens created by another implementation are not accepted: users
  sign in again, or you run both side by side during the move.
- The CSRF token is derived as an HMAC of the session ID under the
  per-session secret, in this module's own domain
  (`namespace + "/csrf/v1"`). If your old derivation differs, switching
  invalidates the CSRF tokens in pages already rendered and the sessions
  that depend on them; plan a cut-over window.
- Values the old code kept next to the session, such as a flag that the
  user still has to enrol a second factor, go in `Session.Data`.
