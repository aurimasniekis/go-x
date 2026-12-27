# auth/token

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/token.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/token)

Opaque, prefixed bearer tokens (API tokens, personal access tokens,
service tokens) and a storage-backed manager that issues, authenticates,
lists and revokes them. Only lookup digests are stored. Standard library
only, plus the sibling `ulid` module for record IDs (`tok_` + lowercase ULID).

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/token@latest
```

## Usage

Pick a format per kind of token, give the manager a store, and issue:

```go
var apiTokens = token.MustFormat("acme", "at") // acme_at_<43 base64url>

hasher, err := token.NewHMAC(apiTokens.Prefix(), token.HMACKey{Version: 1, Secret: key})
m, err := token.NewManager(apiTokens, store, // your token.Store[Scope]
    token.WithHasher(hasher),
    token.WithAudit(func(ctx context.Context, e token.Event) { /* log e */ }),
)

raw, rec, err := m.Issue(ctx, token.IssueInput[Scope]{
    Name:    "ci deploy",
    OwnerID: userID,
    Scope:   Scope{Perms: []string{"deploy"}},
    TTL:     90 * 24 * time.Hour,
    CIDRs:   cidrs, // from token.ParseCIDRs, optional
})
// Show raw to the user once. rec.Hint helps them recognize it later.
```

Authenticate a request:

```go
rec, err := m.Authenticate(ctx, bearer, clientAddr)
switch {
case errors.Is(err, token.ErrInvalid):
    // 401: malformed, unknown, revoked, expired, wrong source address
    // or owner refused - deliberately indistinguishable.
case err != nil:
    // 500: the store failed; not the caller's fault.
default:
    // rec.OwnerID and rec.Scope say who and what.
}
```

Recheck a token that was authenticated earlier, for example while a stream stays
open. It records no use and writes nothing:

```go
_, err := m.ValidateID(ctx, rec.ID) // token.ErrInvalid once revoked, expired or owner refused
```

To make a change only while the token works, check it in the transaction that
stores the change (the store must implement `token.TxStore`). A refusal here
calls no audit hook:

```go
_, err := m.ValidateIDTx(ctx, tx, rec.ID)
```

Keep the tokens an application issued before it used this module: describe
how to recognize one and how its stored digest is computed, and copy the old
records into the store. New tokens are still issued in the format above:

```go
m, err := token.NewManager(apiTokens, store,
    token.WithLegacyFormat(oldFormat{}), // your token.LegacyFormat
)
```

See [Keeping existing tokens](docs/legacy-tokens.md).

Child tokens (`IssueInput.ParentID`) inherit the owner and source
restrictions, cannot outlive their parent and are revoked with it.

## Public identifiers

Opt in to tokens that can be named without their secret:

```go
var apiKeys = token.MustPublicIDFormat("acme", "") // acme_<id>_<secret>; or a kind: acme_at_<id>_<secret>

m, err := token.NewManager(apiKeys, store, // a token.PublicIDStore
    token.WithPreviousFormat(apiTokens, nil), // acme_at_ tokens issued before still work
)

raw, rec, err := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: userID})
// rec.PublicID is the 8-character identifier, also in m.List results.

found, err := m.FindByPublicID(ctx, rec.PublicID) // no secret needed
safe := apiKeys.Redact(logLine)                   // acme_<id>_[REDACTED]
```

The store must implement `token.PublicIDStore` (`MemoryStore` does; see
[Implementing a store](docs/storage.md)). `Format.Pattern` gives the same
rule to other maskers, such as the `redact` module's `WithPatterns`.

## Behaviour

- **Format**: `<app>_<kind>_` plus 32 random bytes in 43 base64url
  characters; no checksum. `NewPublicIDFormat` adds an 8-character random
  identifier (40 bits) before the secret and makes the kind optional.
  `Format.Check` validates the shape (canonical encoding included) before
  any lookup.
- **Digests**: SHA-256 over a domain and the token by default;
  `NewHMAC` adds a server key with versions, so keys rotate without
  invalidating tokens (digest = version byte + MAC).
- **Lifetimes**: 1 minute to 366 days, 30 days by default; "never
  expires" only with `WithNeverExpires(true)`.
- **Source restrictions**: CIDRs no broader than /16 (IPv4) or /48 (IPv6)
  by default; a token with CIDRs is refused when the address is unknown.
- **Last use**: written at most once per minute per token, with a
  conditional update so concurrent requests do not all write.
- **Errors**: every refused token gives exactly `ErrInvalid`; the reason
  goes to the audit hook. Store failures are returned wrapped.
- **Storage**: implement `token.Store[S]`; check it with
  `tokentest.Run`. `MemoryStore` is included for tests.

- **Transactions**: `IssueTx`, `RevokeTx`, `RevokeOwnerTx` and the purpose methods take the
  caller's `Querier` (a `*sql.Tx`) when the store implements
  `token.TxStore`; otherwise they return `ErrTxUnsupported`.
- **Revoking**: `Revoke` is not an error for a revoked token.
  `RevokeReport` (and `RevokeReportTx`) also returns whether the call ended
  the token or a descendant. It needs a store that implements the optional
  `token.RevokeReporter` (`token.TxRevokeReporter` in a transaction);
  otherwise it returns `ErrRevokeReportUnsupported`.
- **Revoking an owner**: `RevokeOwner` (and `RevokeOwnerTx`) revokes every
  token of one owner, child tokens included, and returns how many it newly
  revoked. It needs nothing new from the store; an empty owner returns
  `ErrInvalidOwner`.
- **Expiry at a time**: `IssueInput.ExpiresAt` sets the expiry instead of a
  `TTL`, within the same bounds; it cannot be combined with `TTL` or
  `NeverExpires`.
- **Rename and expiry**: `Rename` and `SetExpiry` (and `RenameTx`,
  `SetExpiryTx`) change a token's name or lifetime without re-issuing it,
  with the same TTL bounds, never-expires and parent rules as `Issue`.
  They need a store that implements the optional `token.Updater` (and
  `token.TxUpdater` for the Tx methods); otherwise they return
  `ErrUpdateUnsupported`.
- **Purpose tokens**: `IssuePurpose` stores a secretless record with a
  `Purpose` (no raw token, no digest); `FindPurpose` looks it up.

## Guides

- [Issuing and authenticating tokens](docs/issuing.md)
- [Keeping existing tokens](docs/legacy-tokens.md)
- [Implementing a store](docs/storage.md)
- [Digests and key rotation](docs/hashing.md)
- [Threat model](docs/threat-model.md)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
