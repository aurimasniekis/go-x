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
  vetted them. Names are free text from the client: display them escaped, never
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

## Connected applications

```go
grants, err := a.oauth.Grants(ctx, user.ID)           // not revoked, newest first
err = a.oauth.RevokeGrant(ctx, user.ID, grantID)      // ErrNotFound for others' grants
```

Revoking a grant invalidates its access and refresh tokens at once. The
`Event` hook reports approvals, denials, revocations and reuse.
