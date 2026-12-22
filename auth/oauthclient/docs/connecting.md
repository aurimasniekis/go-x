---
title: Connecting and disconnecting
weight: 10
summary: "Write the connect and callback handlers, handle a denied or stale callback, and disconnect with token revocation."
---

## Configure

Register your application with the provider and put what it gives you in an
`oauth2.Config`: client ID and secret, redirect URL, scopes, and the
authorization and token URLs. `oauthclient.New` copies it.

If `Endpoint.AuthStyle` is unset, the client authenticates with an HTTP Basic
header, or with form parameters when there is no secret (a public client). The
library never probes the style: a probe sends the request twice, and a refresh
token may only be usable once. Set `oauth2.AuthStyleInParams` if your provider
does not accept the header.

## The two handlers

```go
// POST /integrations/connect (a signed-in user)
authURL, err := m.Connect(r.Context(), userID, oauth2.AccessTypeOffline)
if err != nil { ... }
http.Redirect(w, r, authURL, http.StatusSeeOther)

// GET /integrations/callback (the registered redirect URL)
account, err := m.Callback(r.Context(), userID, r.URL.Query())
```

`userID` must come from your own session in both handlers, never from the
request parameters. The state is random, single-use, kept as a digest, expires
after ten minutes (`WithFlowLifetime`) and is only accepted back for the same
owner, so a callback URL planted on another user does nothing. PKCE (S256) is
always used and its verifier is stored sealed.

Some providers return a refresh token only when asked to (for example with
`oauth2.AccessTypeOffline` or an extra scope). Without one the account works
until the access token expires and then needs connecting again.

## Callback errors

| Error | Meaning |
| ----- | ------- |
| `ErrInvalidState` | Unknown, reused or expired state, or another user's. Offer to start again. |
| `*AuthorizationError` | The provider redirected with an error, such as `access_denied`. |
| `*TokenError` with `Op` `"exchange"` | The provider refused the code. |
| anything else | Network, store or sealer failure. |

No failure changes an existing connection: it keeps working, and an account in
`reauth_required` stays there.

To record which external account was connected, call the provider's API with
`m.Client(userID)` after `Callback` succeeds.

## Disconnect

```go
err := m.Disconnect(ctx, userID)
if errors.Is(err, oauthclient.ErrRevoke) {
    // Removed here, but the provider may still list the app: tell the user.
}
```

The account and pending flows are deleted first. Then, with
`WithRevocationURL` (an [RFC 7009](https://www.rfc-editor.org/rfc/rfc7009)
endpoint), the refresh token is revoked, or the access token if there is no
refresh token. Without the option nothing is sent; many providers have no
revocation endpoint.

Connecting again over an existing account replaces the stored tokens without
revoking the old ones, because many providers revoke the whole grant, which
would include the new tokens.
