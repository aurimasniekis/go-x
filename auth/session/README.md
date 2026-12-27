# auth/session

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/session.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/session)

Server-side browser sessions: tokens, idle and absolute expiry, rotation, revocation, CSRF, cookies, origin checks, safe redirects and HTTP middleware.

- **Sessions** live in your database behind a small `Store` interface. The
  browser holds a 256-bit random token in a `__Host-` cookie; the store
  holds only its digest (SHA-256, or keyed HMAC with versioned keys).
- **Lifetimes**: idle timeout 30 minutes, absolute lifetime 12 hours, last
  use written at most once a minute. All configurable.
- **Rotation** on every privilege change, revocation of one session, all
  sessions of a user, or all but the current one, and a purge that can keep
  ended sessions for a while (`WithRetention`). `RevokeIDReport` says
  whether a revoke ended anything, and a late request with a rotated token
  never clears the new cookie.
- **Step-up**: "limited" sessions while a second factor is pending, and
  `RequireRecent` for actions that need a fresh password or second factor
  (5-minute window). A confirmation is recorded in place
  (`Reauthenticate`): the token and CSRF token of other tabs keep working.
- **Lookup by ID** (`ValidateID`) for upload links or OAuth connections that
  store the session ID, with the same rules as a token.
- **CSRF**: tokens derived with HMAC from a per-session secret, sent in
  `X-CSRF-Token`, plus an Origin / Sec-Fetch-Site check on every unsafe
  request.
- **Safe redirects** after sign-in, with shared test vectors.
- **Transactions**: create, validate, rotate and revoke inside your SQL
  transaction (`CreateTx`, `ValidateTx`, `RotateTx`, an optional `TxStore`).
- **Revocation signal**: open streams (SSE, WebSocket) end when their
  session is revoked (`Revocations`, `Manager.Watch`).
- **Bearer sessions** for clients without cookies, with caller-defined
  revocation scopes (`BearerMiddleware`, `RevokeScope`, `WithCheck`).

Standard library only, apart from the go-x `ulid` module for session IDs (`ses_` + lowercase ULID).

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/session@latest
```

## Usage

```go
m, err := session.NewManager(store, session.WithNamespace("acme"))
if err != nil {
    return err
}
cookie := session.Cookie{Name: "acme_session", Secure: true}

// Sign-in handler, after the password was checked:
token, _, err := m.Create(ctx, session.CreateInput{
    UserID: user.ID, Method: "password", IP: clientIP, UserAgent: r.UserAgent(),
})
if err != nil {
    return err
}
http.SetCookie(w, cookie.New(token))
next, _ := session.SafeRedirect(r.FormValue("next"), "/login", "/logout")
http.Redirect(w, r, next, http.StatusSeeOther)

// Every browser route:
mux := http.NewServeMux()
handler := m.Middleware(session.MiddlewareConfig{
    Cookie: cookie,
    Origin: "https://app.example.com",
})(mux)

// In a handler:
s, ok := session.FromContext(r.Context())
csrf := m.CSRFToken(s) // render into the page; scripts send it as X-CSRF-Token
```

`store` is your implementation of `session.Store`; `session.NewMemoryStore()`
works for tests. The examples on pkg.go.dev cover the whole API.

## Guides

- [Setting up sessions in a web application](docs/setup.md)
- [Second factors and step-up](docs/step-up.md)
- [Implementing a store](docs/storage.md)
- [Sessions in your transaction](docs/transactions.md)
- [Ending open streams on revocation](docs/streams.md)
- [Bearer sessions and scopes](docs/bearer.md)
- [Threat model](docs/threat-model.md)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
