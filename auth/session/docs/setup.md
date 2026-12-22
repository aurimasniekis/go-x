---
title: Setting up sessions
weight: 10
summary: "Create a manager, sign users in and out, protect routes with the middleware, use CSRF tokens in pages and scripts, and re-check long-lived responses."
---

This guide wires the module into a typical server-rendered or
single-page web application.

## The manager

```go
m, err := session.NewManager(store,
    session.WithNamespace("acme"),     // separates digests and CSRF tokens from other apps
    session.WithHasher(hasher),        // optional: keyed digests, see below
    session.WithAudit(auditHook),      // optional: record refusals, revocations, ...
)
```

Defaults: idle timeout 30 minutes (`WithIdle`), absolute lifetime 12
hours (`WithAbsolute`), reauthentication window 5 minutes
(`WithReauthWindow`), last use written once a minute
(`WithTouchEvery`). `NewManager` refuses inconsistent values, such as an
idle timeout longer than the absolute lifetime.

When the server has a secret store, use keyed digests:

```go
hasher, err := session.NewHMAC("acme/session/v1",
    session.HMACKey{Version: 2, Secret: currentKey},  // new sessions
    session.HMACKey{Version: 1, Secret: previousKey}, // until its sessions expire
)
```

After a key rotation, keep the previous key listed for one absolute
lifetime (12 hours by default); after that no session can still need it.

## The cookie

```go
cookie := session.Cookie{Name: "acme_session", Secure: true}
```

With `Secure` the cookie is named `__Host-acme_session`, which browsers
only accept over HTTPS with `Path=/` and no `Domain`, so a subdomain cannot
plant or overwrite it. Leave `Secure` off only for local development over
plain HTTP. The cookie is `HttpOnly` and `SameSite=Lax`, and is a browser
session cookie unless you set `MaxAge`; the server-side lifetimes apply
either way.

## Signing in

Create a new session only after the user proved who they are, and always
a new one:

```go
token, s, err := m.Create(ctx, session.CreateInput{
    UserID:    user.ID,
    Method:    "password",
    Limited:   user.HasSecondFactor, // see the step-up guide
    IP:        clientIP,             // the real client address, after your proxy handling
    UserAgent: r.UserAgent(),
})
if err != nil {
    return err
}
http.SetCookie(w, cookie.New(token))
```

Redirect to where the user wanted to go only through `SafeRedirect`:

```go
next, _ := session.SafeRedirect(r.FormValue("next"), "/login", "/logout")
http.Redirect(w, r, next, http.StatusSeeOther)
```

It accepts only same-site paths and refuses anything a browser or proxy
might read as another host (`//evil.example`, `/\evil.example`,
`/%2F%2Fevil.example`), dot segments, control characters and the denied
prefixes. Refused targets come back as `/`. If a web front end checks
redirect targets too, test it against
`testdata/safe-redirect-vectors.json` from this module.

## Protecting routes

```go
handler := m.Middleware(session.MiddlewareConfig{
    Cookie: cookie,
    Origin: "https://app.example.com",
})(mux)
```

For every request the middleware:

1. refuses unsafe methods (`POST`, `PUT`, `PATCH`, `DELETE`, ...) unless
   the `Origin` header names your origin or, without one,
   `Sec-Fetch-Site` is `same-origin`. This applies to anonymous requests
   too, so other sites cannot submit your sign-in form;
2. loads the session from the cookie. A refused cookie is cleared and the
   request continues without a session;
3. refuses unsafe requests that have a session but no valid CSRF token in
   `X-CSRF-Token` (or the `CSRFFormField` of a form);
4. puts the session in the request context.

Store errors are not treated as "signed out": the middleware answers
them with `500` (or your `OnError`), so a database hiccup does not clear
every user's cookie.

The middleware authenticates; it does not authorize. Handlers decide
what needs a session:

```go
s, ok := session.FromContext(r.Context())
if !ok || s.Limited {
    http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
    return
}
```

API clients that send bearer tokens have no browser and send no
`Origin` header. Route them to their own handler chain instead of through
this middleware.

For local development on `http://localhost:8080`, set `Secure: false`
on the cookie and `LoopbackAlias: true`, so pages opened as
`http://127.0.0.1:8080` also pass the origin check.

## CSRF tokens

`m.CSRFToken(s)` is the same for the whole session (it changes on
rotation). Render it into pages and send it with every unsafe request:

```html
<meta name="csrf-token" content="{{ .CSRF }}">
<script>
  const csrf = document.querySelector('meta[name="csrf-token"]').content;
  fetch("/api/projects", { method: "POST", headers: { "X-CSRF-Token": csrf }, body });
</script>
```

Plain HTML forms can carry it in a hidden field instead. Set
`CSRFFormField` in the middleware configuration (for example
`"csrf"`): when the `CSRFHeader` is absent, the middleware reads the token
from that field of a `application/x-www-form-urlencoded` body, and
handlers can still read the form afterwards. Multipart forms must send the
header.

```html
<input type="hidden" name="csrf" value="{{ .CSRF }}">
```

## Signing out

```go
if token, ok := cookie.Value(r); ok {
    if err := m.Revoke(ctx, token, session.ReasonLogout); err != nil {
        return err
    }
}
http.SetCookie(w, cookie.Clear())
```

`Revoke` ignores unknown and already revoked tokens, so signing out twice
is harmless. After a password change or when disabling an account, end
the user's other sessions with `m.RevokeUser(ctx, userID, current.ID, reason)`
(an empty `current.ID` ends all of them). A "where you are signed in" page
uses `m.List` and `m.RevokeID`.

`RevokeID` returns nil for a session that was already revoked. When the
difference matters, such as to answer 404 or to record the sign-out once,
use `RevokeIDReport`:

```go
ended, err := m.RevokeIDReport(ctx, current.UserID, id, "revoked_by_user")
switch {
case errors.Is(err, session.ErrNotFound) || err == nil && !ended:
    http.NotFound(w, r)
case err != nil:
    return err
}
```

It returns true for the one call that revoked the session, including one
that had expired but was not yet purged. The store must implement
`session.ReportStore`, otherwise the call returns
`ErrReportUnsupported`; `RevokeID` works with every store.

The middleware clears the cookie of a refused session, except after a
rotation: see
[requests in flight during a rotation](step-up.md#requests-in-flight-during-a-rotation).

## Long-lived responses

`Authenticate` records use; `Validate` does not. An open server-sent
event stream should re-check its session periodically with `Validate`,
so that it stops when the session is revoked or expires, without keeping
the session alive by itself.

## Logging

Secrets stay out of logs and formatted output. `%v`, `%+v` and `%#v` never show a session's CSRF secret, and `slog` gets the same treatment through `LogValue`, which also leaves out the `Data` map. `HMACKey` and `HMACHasher` print and log `[REDACTED]` in place of their key material. Logging a session (`slog.Info("signed in", "session", s)`) is therefore safe, but log its `ID` rather than anything a browser holds.

## Cleaning up

Revoked, idle and expired sessions stay in the store until `m.Purge(ctx)`
deletes them. Run it periodically, for example hourly.

To keep a history of ended sessions, give the manager a retention period:

```go
m, err := session.NewManager(store, session.WithRetention(30*24*time.Hour))
```

`Purge` then deletes a session only once it has been ended (revoked or
rotated, idle, or past its absolute lifetime) for that long. Kept sessions
are refused like any ended one and `m.List` does not show them; read the
history from your own tables. The store must implement
`session.RetentionStore`. Only `Manager.Purge` applies the retention: a
job that calls the store's `Purge` directly still deletes revoked sessions
at once. A kept session that ended only by idling is not marked revoked, so
raising the idle timeout can make it valid again until its absolute
lifetime ends.

## Acting for a session by its ID

An upload link or an OAuth connection can store `Session.ID` and check the
session later, without the token:

```go
s, err := m.ValidateID(ctx, link.SessionID)
if errors.Is(err, session.ErrUnauthorized) {
    // the session ended or your WithCheck function refuses it
} else if err != nil {
    // could not check: answer with a server error
}
```

It applies the same rules as `Validate`, `WithCheck` included, and does not
record a use, so the idle timeout still counts from the user's own last
request. An ID is not a secret and not a credential: only pass one your
server stored itself. Rotation gives the session a new ID, so move stored
IDs when you rotate. The store must implement `session.IDStore`.
