# auth/oauth

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/oauth.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/oauth)

OAuth 2.1 authorization server for MCP clients: authorization code with
PKCE (S256 only), dynamic client registration (RFC 7591), client ID
metadata documents fetched through `netpolicy`, optional static and
dynamically registered confidential clients, rotating refresh tokens with reuse detection,
revocation (RFC 7009), audience binding to one resource (RFC 8707) and the
RFC 8414 and RFC 9728 metadata documents.

It is protocol primitives plus storage-backed managers, not an account
system: your application keeps its users, login and consent page. Standard
library only, plus the sibling modules `netpolicy`, `ratelimit` and
`auth/token`.

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/oauth@latest
```

## Usage

```go
srv, err := oauth.New[Grant](store, // your oauth.Store[Grant]
    oauth.WithIssuer("https://auth.example.com"),
    oauth.WithResource("https://mcp.example.com/mcp"),
    oauth.WithScopes([]oauth.ScopeInfo{{Name: "read", Description: "Read data"}}),
    oauth.WithDCR(0), // dynamic client registration
)

// Token, revocation and registration endpoints and the metadata documents:
mux.Handle("/", srv.Handler())

// Your authorization endpoint:
handle, oerr := srv.Authorize(ctx, clientIP, oauth.AuthorizeParamsFromQuery(r.URL.Query()))
// oerr: redirect to oerr.RedirectURL() if set, else show it to the user.
// Otherwise send the user to your consent page with handle.

// On the consent page, after the user signed in and decided:
req, err := srv.Request(ctx, handle)                       // what to show
redirect, err := srv.Decide(ctx, handle, userID, approved, Grant{Project: "p1"})
http.Redirect(w, r, redirect, http.StatusFound)

// In the MCP endpoint:
g, err := srv.Authenticate(ctx, bearer)
if errors.Is(err, oauth.ErrInvalidToken) {
    w.Header().Set("WWW-Authenticate", srv.Challenge())
    // 401
}
// g.UserID, g.Scopes and g.Scope (your payload) say who and what.
```

## Behaviour

- **PKCE**: required, S256 only; the verifier is compared in constant time.
- **Redirect URIs**: exact match; only the port of a registered
  `127.0.0.1` or `[::1]` http URI is ignored, registered with one or not (`localhost` is refused unless
  `WithLocalhostRedirects`).
  Schemes like `javascript`, `data` and `file` are denied; other
  private-use schemes must be reverse domain names (contain a dot); http is
  loopback only; repeated authorization parameters are refused; `WithRedirectHosts` restricts https hosts.
- **Codes**: 60 seconds, single use, bound to client, redirect URI and
  verifier; a replay revokes the grant it created, also after the code has
  expired. A code that expired unused is only refused, however often it is
  sent.
- **Refresh tokens**: rotate on every use (30 days, sliding, capped by the
  grant's 180 days); using a rotated one revokes the grant. No grace period by
  default.
- **Repeated refresh tokens**: some clients repeat a refresh token.
  `WithRefreshRepeat` (off) accepts a used one again while nobody has used
  what replaced it, for at most the window you give, and for 10 seconds after
  the rotation; theft is then noticed later, see
  [the threat model](docs/threat-model.md). It needs a
  `RefreshRepeatStore`.
- **Scopes**: the consent page may grant fewer than were requested
  (`Decision.Scopes`, `OnlyScopes`); a refresh may ask for a narrower access
  token (needs a `GrantStore`); clients can be limited to a list
  (`Client.Scopes`, `StaticClient.Scopes`); `WithIgnoreUnknownScopes` drops
  what would be refused.
- **Grants**: a lifetime per decision, or none (`NoExpiry`); with a
  `GrantStore`, `FindGrants`, `RevokeGrants`, last use and revocation reasons.
- **Audience**: tokens are for one resource; `Authenticate` refuses others.
- **Formats**: `<app>_<kind>_<43 base64url>` (`oauth_at_...`), stored as
  digests; `WithHasher` adds a keyed HMAC.
- **Clients**: dynamic public clients (cap of 500 unused ones, oldest
  evicted), client ID metadata documents (on, fetched under a netpolicy
  policy), static clients (off), and clients your application creates, updates and
  deletes (`WithManagedClients`, off; never evicted, public or confidential,
  no dynamic registration needed). Dynamic clients with a secret
  (`WithConfidentialClients`, off; stored as a digest, rotated with
  `RotateClientSecret`).
- **IDs**: `WithClientIDs` admits your own client ID format, also for clients
  moved over from another server; `WithGrantIDs` and `WithTokenIDs` name
  grants and token records.
- **Limits**: per-address token buckets (IPv6 per /64) and persistent
  exponential backoff for client secrets, per client or
  (`WithClientAuthPerAddress`) per client and address.
- **Audit**: `WithAudit` receives events without secrets;
  `WithErrorHook` the causes of `server_error` answers.
- **Transactions**: with a store that implements `TxStore`,
  `WithTransactor` runs each change in one transaction and `WithAuditTx`
  writes the audit entry in it; `DecideTx`, `TokenTx`, `RevokeTx`,
  `RevokeGrantTx`, `RevokeGrantsTx`, `RotateClientSecretTx` and the
  `CreateClientTx`, `UpdateClientTx` and `DeleteClientTx` write in yours.

## Guides

- [Setting up the server](docs/setup.md)
- [The consent page](docs/consent.md)
- [Clients and redirect URIs](docs/clients.md)
- [Implementing a store](docs/storage.md)
- [Transactions and audit](docs/transactions.md)
- [Threat model](docs/threat-model.md)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
