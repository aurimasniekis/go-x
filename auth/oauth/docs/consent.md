---
title: The consent page
weight: 20
summary: "Wire the authorization endpoint and the consent page: what to show, what to check, how to answer, and how users manage grants."
---

OAuth needs a signed-in user to approve each client. This module does not
know your login, so the authorization endpoint and consent page are yours,
and `Authorize`, `Request` and `Decide` are the three calls they make.

## 1. The authorization endpoint

```go
func (a *App) authorize(w http.ResponseWriter, r *http.Request) {
    p := oauth.AuthorizeParamsFromQuery(r.URL.Query())
    handle, oerr := a.oauth.Authorize(r.Context(), clientIP(r), p)
    if oerr != nil {
        if loc := oerr.RedirectURL(); loc != "" {
            http.Redirect(w, r, loc, http.StatusFound) // the client can handle it
            return
        }
        showError(w, oerr) // never redirect: client or redirect URI untrusted
        return
    }
    // Keep handle server-side (session) or in the consent URL fragment-free
    // path or form; it is a secret that identifies this one request.
    http.Redirect(w, r, "/consent?h="+url.QueryEscape(handle), http.StatusFound)
}
```

`Authorize` has already checked the client, the exact redirect URI, PKCE
(S256), the scopes and the resource. If it succeeded, nothing has been
granted yet: a pending request lives for ten minutes.

## 2. Show the request

```go
req, err := a.oauth.Request(r.Context(), handle)
if errors.Is(err, oauth.ErrUnknownRequest) { /* expired or already decided */ }
```

Show the user:

- the **redirect host** (`req.RedirectURI`), prominently: it is the only
  thing that identifies the client;
- the client name and URL, labeled as *claimed by the client*, and for
  `SourceDynamic` and `SourceMetadata` clients a plain warning that nobody
  vetted them (`SourceStatic` and `SourceManaged` clients were set up by the
  operator). Names are free text from the client: display them escaped, never
  as markup;
- each scope with its description, and the resource;
- your own choices that become the grant payload (which projects, which role).

Protect the decision form against CSRF like any state-changing form (see
`auth/session`), and require a fresh login for sensitive scopes if your
policy needs it.

## 3. Decide

```go
redirect, err := a.oauth.Decide(r.Context(), handle, user.ID, approved, Access{Project: chosen})
http.Redirect(w, r, redirect, http.StatusFound)
```

`Decide` consumes the request, so a double click or replay fails with
`ErrUnknownRequest`. On approval it creates the grant and a 60-second code
and returns the client's redirect URI with `code`, `state` and `iss`
(RFC 9207); on denial it returns the same URI with `error=access_denied`.
`userID` must come from your authenticated session, never from the request.

### Let the user choose scopes

`Decide` grants every requested scope. To grant fewer, pass the ticked ones to
`DecideWith`:

```go
res, err := a.oauth.DecideWith(ctx, handle, oauth.Decision[Access]{
    UserID: user.ID, Approve: true, Payload: access,
    Scopes: oauth.OnlyScopes(ticked...), // no names means none, never all
    GrantTTL: 30 * 24 * time.Hour,       // 0: the server's TTL
})
if errors.Is(err, oauth.ErrScopeChoice) {
    // nothing ticked, or a scope that was not requested: show the page again
}
```

The request stays pending after `ErrScopeChoice`. Leave `Scopes` at its zero
value only when the page offers no choice. The client learns what it got from
the `scope` of the token response.

`GrantTTL: oauth.NoExpiry` (or `TTLs.Grant: oauth.NoExpiry` for every grant)
makes a grant that lasts until it is revoked; it needs a
[`GrantStore`](storage.md#grant-administration). Access and refresh tokens
still expire, so a client that stops refreshing leaves a listed but unusable
grant, which `LastUsedAt` shows.

## Connected applications

```go
grants, err := a.oauth.Grants(ctx, user.ID)           // not revoked, newest first
err = a.oauth.RevokeGrant(ctx, user.ID, grantID)      // ErrNotFound for others' grants
```

Revoking a grant invalidates its access and refresh tokens at once. The
`Event` hook reports approvals, denials, revocations and reuse.

## Administration

With a `GrantStore` (`MemoryStore` is one) an administrator can list and
revoke grants across users. Check the caller's rights yourself.

```go
page, err := a.oauth.FindGrants(ctx, oauth.GrantFilter{ClientID: id, ActiveAt: time.Now()})
last := page[len(page)-1] // next page: Before: oauth.Cursor{At: last.CreatedAt, ID: last.ID}

// Every grant of a user, with the reason recorded and one EventRevoked each:
n, err := a.oauth.RevokeGrants(ctx, oauth.GrantSelector{UserID: userID}, "account_closed")
```

The set fields of a `GrantSelector` are ANDed, and an empty one is refused. A
grant keeps the first `RevokeReason`, and counts and `EventRevoked` cover only
the grants a call revoked (with a `GrantStore`; a plain `Store` cannot tell two
concurrent revocations apart). The server sets `user`, `client`,
`code_reuse` and `refresh_reuse` (the `Revoked...` constants).

`LastUsedAt` is recorded on code exchange and refresh, so it is about as fresh
as the access token TTL. `WithLastUse(time.Hour)` also records use in
`Authenticate`, at the price of a write on some API calls.
