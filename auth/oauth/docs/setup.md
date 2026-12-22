---
title: Setting up the server
weight: 10
summary: "Create the server, mount its endpoints, send 401 challenges and connect it to your login, with every default listed."
---

The [`Server`](../server.go) is created once with [`New`](../server.go)
and shared by all requests. Its type parameter is *your* grant payload: what
a user's approval means in your application (a project, a role set, a
workspace). It is stored with the grant and returned by `Authenticate`.

```go
type Access struct{ Project string }

srv, err := oauth.New[Access](store,
    oauth.WithIssuer("https://auth.example.com"),
    oauth.WithResource("https://mcp.example.com/mcp"),
    oauth.WithScopes([]oauth.ScopeInfo{
        {Name: "read", Description: "Read project data"},
        {Name: "write", Description: "Change project data"},
    }),
    oauth.WithAuthorizationEndpoint("https://auth.example.com/authorize"),
    oauth.WithDCR(0),
    oauth.WithAudit(func(ctx context.Context, e oauth.Event) { /* log e */ }),
)
```

`WithIssuer` is the only required option. `New` returns an error wrapping
`ErrInvalidOption` for a malformed issuer or resource, negative lifetimes,
bad scopes or static clients.

## Endpoints

`srv.Handler()` serves, relative to the issuer URL:

| Path | Purpose |
| ---- | ------- |
| `GET /.well-known/oauth-authorization-server` | RFC 8414 metadata (the issuer's path is inserted after the well-known segment) |
| `GET /.well-known/oauth-protected-resource` | RFC 9728 metadata for the resource (the resource path is appended) |
| `POST /oauth/register` | RFC 7591 registration, only with `WithDCR` |
| `POST /oauth/token` | Authorization code and refresh token grants |
| `POST /oauth/revoke` | RFC 7009 revocation |

Mount it at the root of the host. If the resource and the authorization
server are on different hosts, mount the handler on both (each serves the
documents for its own paths). The authorization endpoint is yours: see
[the consent page](consent.md). Responses are `no-store`, request bodies
are limited to 16 KiB and CORS allows any origin (the endpoints use no
cookies), so browser-based MCP clients can use them.

Behind a reverse proxy, give `WithClientIP` a function that returns the
address your trusted proxy setup established; the default is the host of
`RemoteAddr`. The address is only used for rate limiting and audit events.

## Protecting the MCP endpoint

```go
func (a *App) mcp(w http.ResponseWriter, r *http.Request) {
    raw, ok := bearerToken(r) // your parsing of "Authorization: Bearer ..."
    g, err := a.oauth.Authenticate(r.Context(), raw)
    switch {
    case !ok || errors.Is(err, oauth.ErrInvalidToken):
        w.Header().Set("WWW-Authenticate", a.oauth.Challenge())
        http.Error(w, "unauthorized", http.StatusUnauthorized)
        return
    case err != nil:
        http.Error(w, "unavailable", http.StatusServiceUnavailable) // store outage
        return
    }
    // g.UserID, g.Scopes (OAuth scopes) and g.Scope (your payload).
}
```

`Authenticate` returns exactly `ErrInvalidToken` for every refusal. Routing
between OAuth tokens and other credentials (API tokens, sessions) stays in
your application: check the token prefix, then pick the verifier.

## Defaults

| Setting | Default | Option |
| ------- | ------- | ------ |
| Consent request lifetime | 10 minutes | `WithTTLs` |
| Authorization code | 60 seconds | `WithTTLs` |
| Access token | 1 hour | `WithTTLs` |
| Refresh token | 30 days, renewed on rotation | `WithTTLs` |
| Grant (absolute) | 180 days | `WithTTLs` |
| Token format | `oauth_<kind>_<43 chars>` | `WithTokenPrefix` |
| Digests | unkeyed SHA-256 | `WithHasher` |
| Dynamic registration | off; cap of 500 unused clients | `WithDCR` |
| Metadata documents | on, zero `netpolicy.Policy` | `WithMetadataDocuments`, `WithoutMetadataDocuments` |
| Client ID format | `<app>_cl_...`, `<app>_cc_...` | `WithClientIDs` ([clients](clients.md#your-own-client-id-format)) |
| Grant and token record IDs | random | `WithGrantIDs`, `WithTokenIDs` |
| Client secret backoff keys | client, address | `WithClientAuthPerAddress` |
| Static clients | none | `WithStaticClients` |
| Confidential dynamic clients | off | `WithConfidentialClients` |
| Managed clients | off | `WithManagedClients` |
| `localhost` redirect URIs | refused | `WithLocalhostRedirects` |
| Register limit | burst 5, one per 10 s, per address | `WithLimits` |
| Authorize limit | burst 30, one per 2 s | `WithLimits` |
| Token and revoke limit | burst 30, one per second | `WithLimits` |
| Clock | `time.Now` | `WithClock` |

Limits are in memory and per process. Replace the buckets in `Limits` for a
different shape, and pass a `ratelimit.Backoff` over a shared store when
several processes serve the endpoints.

## Housekeeping

Schedule `srv.Purge(ctx)` (for example with a ticker goroutine; hourly is plenty) so abandoned authorization requests do not pile up. It deletes expired
pending requests at once (when the store implements `RequestPurger`, as
`MemoryStore` does), codes, tokens and grants a day past expiry so that
replays are still recognized, and it prunes the default `ClientAuth` backoff
store. A `ratelimit.Backoff` you pass in `Limits` is yours to prune. Expired records are refused whether or not they
have been purged.
