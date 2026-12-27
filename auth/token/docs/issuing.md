---
title: Issuing and authenticating tokens
weight: 10
summary: "Choose a format, issue tokens with lifetimes, source restrictions and parents, authenticate requests, and audit what happens."
---

A [`Manager`](../manager.go) handles one kind of token. An application
with API tokens and, say, service tokens creates two formats and two
managers (they can share a store table if the digests use different
domains, which the default hasher does).

## Formats

```go
var (
    apiTokens     = token.MustFormat("acme", "at")  // acme_at_...
    serviceTokens = token.MustFormat("acme", "svc") // acme_svc_...
)
```

The app and kind are lowercase letters and digits. They become part of
every token, so pick them once: changing a prefix invalidates every token
issued with it. A distinctive app prefix lets secret scanners (yours or a
code host's) recognize leaked tokens with a simple pattern such as
`acme_at_[A-Za-z0-9_-]{43}`.

### Public identifiers

`NewPublicIDFormat` (or `MustPublicIDFormat`) makes tokens that carry a
random identifier before the secret:

| Call | Token |
| ---- | ----- |
| `MustPublicIDFormat("acme", "at")` | `acme_at_k3j7qz2a_<43 base64url>` |
| `MustPublicIDFormat("acme", "")` | `acme_k3j7qz2a_<43 base64url>` |

The identifier is 8 lowercase base32 characters. It is not a secret: it is
stored in `Record.PublicID`, so `Issue` and `List` return it, and
`Manager.FindByPublicID` finds the record from it alone. Use it in support
requests, logs and revocation tools. Finding a record proves nothing about
the caller: check that they may see or revoke it. The token is still
authenticated by the digest of the whole string.

The manager needs a `token.PublicIDStore`; with any other store
`NewManager` returns `ErrPublicIDUnsupported`, so an identifier is never
dropped silently. Identifiers are unique in the store. In the very unlikely
case that a new one is taken, `Issue` returns `ErrDuplicate`; call it again.

`Format.Redact` masks the secret of every token of the format in a text and
keeps the prefix and identifier (`acme_at_k3j7qz2a_[REDACTED]`). With the
`redact` module, add the format's pattern:

```go
r := redact.New(redact.WithPatterns(apiTokens.Pattern()))
```

A built-in rule of `redact` that runs first, such as the one for
`Bearer ...`, masks the whole token, identifier included.

#### Changing the format of issued tokens

Tokens issued before stay valid when the manager is told about their format:

```go
m, err := token.NewManager(token.MustPublicIDFormat("acme", "at"), store,
    token.WithPreviousFormat(token.MustFormat("acme", "at"), oldHasher))
```

Pass the hasher the old manager used, or nil if it used the default. Old
records have no `PublicID`; show their `Hint` instead. For tokens that
this module did not issue, see [Keeping existing tokens](legacy-tokens.md).

## Issuing

```go
m, err := token.NewManager(apiTokens, store,
    token.WithHasher(hasher),           // see the key rotation guide
    token.WithOwnerCheck(userIsActive), // optional
    token.WithAudit(auditHook),         // optional
)

raw, rec, err := m.Issue(ctx, token.IssueInput[Scope]{
    Name:    "ci deploy",
    OwnerID: user.ID,
    Scope:   requested,
    TTL:     30 * 24 * time.Hour,
})
```

Return `raw` to the user once, with a warning that it cannot be shown
again. Keep `rec` for the response (ID, public ID, name, hint, expiry). Before
calling `Issue`, check that the user may grant `requested`: the manager
does not know your permission model.

### Lifetimes

| Setting | Default | Option |
| ------- | ------- | ------ |
| Shortest TTL | 1 minute | `WithTTLBounds` |
| Longest TTL | 366 days | `WithTTLBounds` |
| TTL when `IssueInput.TTL` is zero | 30 days | `WithDefaultTTL` |
| Tokens that never expire | refused | `WithNeverExpires(true)` |

A token that never expires is a standing credential. Allow it only where
the grant is narrow (one resource, read-only) or something else rotates
it, and set `IssueInput.NeverExpires` with a zero TTL.

To set the expiry itself, such as a date the user picked, use
`IssueInput.ExpiresAt` instead of `TTL`:

```go
raw, rec, err := m.Issue(ctx, token.IssueInput[Scope]{
    OwnerID:   user.ID,
    ExpiresAt: form.ExpiresAt,
})
```

Counted from the manager's time it must lie within the TTL bounds, so a past
time is refused. Combining it with `TTL` or `NeverExpires` is refused too.
All of these return `ErrInvalidTTL`.

### Source restrictions

`IssueInput.CIDRs` limits the addresses a token works from. Parse user
input with `ParseCIDRs`, which refuses ranges with host bits set and
ranges broader than the limits:

```go
cidrs, err := token.ParseCIDRs(form.CIDRs, token.DefaultMinPrefixV4, token.DefaultMinPrefixV6)
```

The defaults (/16 for IPv4, /48 for IPv6) can be changed with
`WithCIDRLimits`, which also applies to `Issue`. A token with CIDRs is
refused when `Authenticate` gets the zero address, so pass the real
client address: behind a proxy, take it from the header your proxy sets
and trust only that proxy.

### Child tokens

Set `IssueInput.ParentID` to issue a token under an active one, for
example a short-lived token handed to a job by a longer-lived one. The
child:

- belongs to the parent's owner (an `OwnerID` that differs is refused);
- cannot expire after the parent, and cannot be "never expires" under a
  parent that expires. With a zero `TTL` the default lifetime is cut back
  to the parent's expiry instead of refused; an explicit `TTL` or
  `ExpiresAt` that would outlive the parent is refused. The clamped lifetime can be shorter than
  the minimum TTL bound. Expiries are compared at whole seconds, so a child
  may outlive its parent by less than one second;
- is checked again after it is stored: if the parent was revoked in the
  meantime, the new token is revoked and `Issue` returns
  `ErrInvalidParent`;
- inherits the parent's CIDRs when it has none, and may only narrow them;
- is revoked whenever the parent (or any ancestor) is revoked, and
  `Authenticate` refuses it while any ancestor is revoked. That check
  costs one store `Get` per ancestor level.

Scope narrowing is an application rule. The manager fails closed: without
a scope check a child must have exactly its parent's scope (compared with
`reflect.DeepEqual`), and any other scope is refused with
`ErrInvalidParent`. Set the rule once with `WithScopeCheck`; it gets the
parent record and the requested scope, and its error refuses the child:

```go
token.WithScopeCheck(func(ctx context.Context, parent token.Record[Scope], s Scope) error {
    if !s.SubsetOf(parent.Scope) {
        return errors.New("scope exceeds the parent's")
    }
    return nil
})
```

If children may take any scope because only trusted code chooses it, say
so explicitly with `token.WithAnyChildScope()`.

## Authenticating

```go
func (a *API) auth(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
        addr, _ := netip.ParseAddrPort(r.RemoteAddr)
        rec, err := a.tokens.Authenticate(r.Context(), raw, addr.Addr())
        switch {
        case !ok || errors.Is(err, token.ErrInvalid):
            http.Error(w, "invalid token", http.StatusUnauthorized)
            return
        case err != nil:
            http.Error(w, "internal error", http.StatusInternalServerError)
            return
        }
        next.ServeHTTP(w, r.WithContext(withToken(r.Context(), rec)))
    })
}
```

Authenticate checks, in order: the format, the digest lookup, revocation,
expiry, the source address and the owner check. Every refusal returns the
same unwrapped `ErrInvalid`; only a failure to look the token up (store
or hasher error) is returned differently, so that an outage gives a 500
instead of logging everyone out.

The scope in the returned record is what was granted at issue time. If
your permissions can shrink after that (a user loses a role), intersect
the token's scope with the owner's current permissions when you use it.

### Rechecking a token

A request that outlives the moment it was authenticated, such as an event
stream, can recheck its token by ID without the raw value:

```go
if _, err := m.ValidateID(ctx, rec.ID); err != nil {
    return err // close the stream
}
```

`ValidateID` refuses a revoked or expired token, one with a revoked ancestor
and one whose owner the owner check refuses, with the same `ErrInvalid` (and
audit event) as `Authenticate`; a store failure is returned wrapped. It
records no use, extends nothing and writes nothing. `Get` with
`Record.Active` is not enough for this: it skips the ancestor and owner
checks.

It does not check source CIDRs (use `rec.AllowsAddr`), and it accepts purpose
tokens, which have no secret. An ID is not a credential, so pass only IDs
taken from a record your server trusts.

To make a change only while the token that asks for it works, check it in the
transaction that stores the change:

```go
if _, err := m.ValidateIDTx(ctx, tx, rec.ID); err != nil {
    return err // roll back
}
```

`ValidateIDTx` reads the record and its ancestors through `tx` and needs a store
that implements `token.TxStore`, or returns `ErrTxUnsupported`. It does not lock
the record: with a database that has concurrent writers, a revocation can commit
before your change does. A refusal is not reported to the audit hook, which could
wait for the connection the transaction holds; record it after the transaction.
The owner check does run, and must not write to the database or wait for that
connection.

### Last use

On success the manager writes `LastUsedAt` and `LastUsedIP` when more
than a minute (`WithTouchEvery`) has passed since the recorded use. The
store applies the write only if the stored time is still old, so a burst
of concurrent requests writes once. A failed write does not fail the
request; it is reported to the audit hook as `EventTouchFailed`.

## Listing and revoking

```go
recs, err := m.List(ctx, token.Filter{OwnerID: user.ID})
rec, err := m.Get(ctx, id)
if rec.OwnerID != user.ID {
    return errNotYours
}
err = m.Revoke(ctx, id) // also revokes its children
```

`Revoke` returns nil for a token that was revoked before. When that matters,
for example to notify the owner once, use `RevokeReport`:

```go
ended, err := m.RevokeReport(ctx, id)
```

`ended` is true when this call revoked the token or one of its descendants,
and false when all of them were revoked already. An expired token that was
never revoked counts as ended. The store decides this in the write itself, so
it needs the optional `token.RevokeReporter`; without it the method revokes
nothing and returns `ErrRevokeReportUnsupported`. `RevokeReportTx` needs
`token.TxStore` and `token.TxRevokeReporter`.

### Revoke everything an owner holds

After a password reset or when an account is closed:

```go
n, err := m.RevokeOwner(ctx, user.ID) // child tokens included
```

`n` counts the tokens this call revoked, so a second call returns 0. Tokens of
other owners stay. An empty owner returns `ErrInvalidOwner` and revokes nothing.

It lists the owner's tokens and revokes them one by one, with any store. It is
therefore not atomic: after an error some tokens stay active (call again), and a
token issued at the same moment may survive. `RevokeOwnerTx` does the same in
your transaction, so it commits or rolls back with, say, the password change; it
needs `token.TxStore`. See [storage](storage.md#transactions).

### Rename and change the expiry

```go
err = m.Rename(ctx, id, "ci deploy (prod)")
err = m.SetExpiry(ctx, id, time.Now().Add(90*24*time.Hour)) // zero time = never
```

`SetExpiry` takes the new expiry as a time and applies the same rules as
`Issue`: counted from now it must lie within the TTL bounds
(`ErrInvalidTTL`), the zero time means "never" and needs
`WithNeverExpires(true)`, and a child cannot be set past its parent's expiry
(`ErrInvalidParent`). A token cannot be shortened below an active child's
expiry (`ErrInvalidTTL`): shorten the children first. It can extend or shorten
a lifetime and can revive an expired token. Revoked and unknown tokens return
`ErrNotFound`. Both methods need a store that implements `token.Updater`,
otherwise they return `ErrUpdateUnsupported`; `RenameTx` and `SetExpiryTx` need
`token.TxStore` and `token.TxUpdater`. Like `Revoke`, they do not check who
is asking.

`List` includes expired records; `Record.Active` tells them apart.
`Revoke` does not check who is asking: always load the record and check
ownership first.

## Audit

`WithAudit` receives an `Event` for every issue, authentication,
refusal (with a `Reason`), revocation, rename (`EventRenamed`, with the new
`Name`), expiry change (`EventExpiryChanged`, with the new `ExpiresAt`) and
failed touch. Events carry
token and owner IDs and the source address, never the token or its
digest. Log refusals with their reason, count them for alerting, and keep
issue and revoke events as the audit trail. The hook runs synchronously,
so hand slow work to a queue.
