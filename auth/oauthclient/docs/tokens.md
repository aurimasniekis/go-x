---
title: Tokens, refresh and reauthorization
weight: 20
summary: "How access tokens are refreshed: single-flight, rotation, invalid_grant and reauth_required, retries, and handling a 401."
---

## Getting a token

Use whichever fits the API library you have:

- `m.Client(owner)` or `m.Transport(owner, base)`: an `http.Client` that sets
  the `Authorization` header, using each request's context. A redirect to
  another scheme or host does not get the token.
- `m.Token(ctx, owner)`: the token itself. It never carries the refresh token.
- `m.TokenSource(ctx, owner)`: an `oauth2.TokenSource` for libraries that
  want one. Do not wrap it in `oauth2.ReuseTokenSource` (which
  `oauth2.NewClient` does): that caches the token and hides a disconnect or
  reauthorization until it expires.

Every call reads the store, so a disconnect takes effect at once.

## When it refreshes

A token is refreshed when it expires within the leeway (`WithLeeway`, one
minute). A response without `expires_in` is assumed to last an hour
(`WithDefaultLifetime`). Keep the leeway well below the provider's token
lifetime, or every call refreshes.

If the API rejects a token that should still be valid, ask for another, naming
the rejected one so that many failing requests cause one refresh:

```go
tok, err := m.Refresh(ctx, userID, rejected)
```

The transport does not do this by itself, since only your code knows whether a
request is safe to send again.

## Single-flight and cancellation

Concurrent callers for one owner share one request to the token endpoint. The
caller that starts it finishes it even if its context is canceled, bounded by
`WithTimeout` (30 seconds): abandoning a refresh can lose a rotated token. The
other callers return when their context ends.

## Rotation

When the response carries a new refresh token, it is stored together with the
access token in one write before the access token is returned. If the store
fails, the call fails; the manager keeps the new tokens in memory and writes
them on the next call, without presenting the replaced token again. Those
tokens are lost if the process exits before the store recovers, and the user
then has to connect again.

## Reauthorization

A response with `invalid_grant` means the refresh token is dead. The account
becomes `reauth_required`, calls return `ErrReauthRequired` without contacting
the provider, and only a successful `Callback` clears it. `m.Account` reports
the state and reason, for a "reconnect" banner:

```go
a, err := m.Account(ctx, userID)
if err == nil && a.State == oauthclient.StateReauthRequired {
    // a.ReauthReason is "invalid_grant", "no_refresh_token", ...
}
```

Providers that signal this differently need a classifier. It replaces the
default, so call `IsInvalidGrant` to keep it:

```go
oauthclient.WithClassifier(func(err error) bool {
    var re *oauth2.RetrieveError
    return oauthclient.IsInvalidGrant(err) ||
        errors.As(err, &re) && re.ErrorCode == "consent_required"
})
```

The error given to the classifier holds the raw response body. Do not log it.

## Transient failures

Everything else leaves the account connected. Network errors, HTTP 429 and
5xx responses are tried three times with exponential backoff
(`WithRetry`; a `Retry-After` in seconds is honoured up to the policy's
maximum). Other error responses, such as `invalid_client`, are not retried.
If the old access token has not expired yet, it is returned instead of the
error; otherwise the call fails and the next one tries again.

A provider that rotates refresh tokens may have accepted a request whose
response was lost. The retry then gets `invalid_grant` and the user has to
connect again; OAuth offers no way around that.

Errors from the token endpoint are `*TokenError` values with the status and
error code, never the response body.
