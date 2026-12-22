---
title: Implementing a store
weight: 40
summary: "Keep clients, requests, codes, grants and tokens in your database: the Store contract, atomicity rules, a schema sketch and the conformance suite."
---

The server keeps its records through [`Store[S]`](../store.go), which your
application implements over its database. `MemoryStore` is fine for tests
and single-process tools; it loses everything on exit.

## The contract

| Records | Methods | Notes |
| ------- | ------- | ----- |
| Clients | `PutClient`, `Client`, `CountUnusedClients`, `EvictOldestUnused` | `PutClient` upserts. Unused means `LastUsedAt` is zero. |
| Pending requests | `PutRequest`, `Request`, `TakeRequest` | Keyed by the digest of the handle. **`TakeRequest` is atomic**: delete and return, one winner. |
| Codes | `PutCode`, `Code`, `TakeCode` | `Code` reads without consuming (the server checks client, redirect URI and PKCE with it first); it must return `UsedAt`, or the replay of an expired code goes unnoticed. **`TakeCode(at)` is atomic** and keeps the row: it sets `UsedAt` to `at` and returns the record *as it was*, so a zero `UsedAt` means first use. |
| Grants | `PutGrant`, `Grant`, `RevokeGrant`, `ListGrants` | `RevokeGrant` is idempotent and keeps the first `RevokedAt`. `ListGrants` omits revoked grants, newest first. |
| Tokens | `PutToken`, `TokenByDigest`, `MarkRefreshUsed` | **`MarkRefreshUsed` is atomic**: true for exactly one caller. |
| Housekeeping | `Purge(before)` | Deletes records that expired before the time; a grant with a zero `ExpiresAt` has not. |
| Housekeeping (optional) | `RequestPurger.PurgeRequests(before)` | Deletes pending requests that expired before the time; `Server.Purge` calls it with the current time. |

### Confidential clients

To use `WithConfidentialClients`, implement the optional `ClientSecretStore`
and persist the four extra `Client` fields: `AuthMethod`, `SecretDigest`,
`OldSecretDigest` and `OldSecretExpiresAt` (empty digests and the zero time
for public clients).

| Method | Notes |
| ------ | ----- |
| `RotateClientSecret(id, digest, oldExpiresAt)` | **Atomic.** The current digest becomes the old one when `oldExpiresAt` is set, else the old one is cleared. |
| `MarkClientUsed(id, at)` | Sets only `LastUsedAt`, so it cannot write back a rotated secret. |

```sql
-- RotateClientSecret: one statement; the right side reads the old row
UPDATE oauth_clients SET
  old_secret_digest = CASE WHEN $3 IS NULL THEN NULL ELSE secret_digest END,
  old_secret_expires_at = $3,
  secret_digest = $2
WHERE id = $1;
```

No row changed means `ErrNotFound`. `New` refuses the option for a store
without these methods, so that a store written before them cannot drop a
secret silently.

`Client`, `PendingRequest` and `Grant` carry a `NoRefresh` flag: persist it, or
clients that registered without `refresh_token` will get refresh tokens.

A missing record is an error wrapping `oauth.ErrNotFound`. Digests are
opaque bytes; use a `BLOB`/`BYTEA` column with a unique index. Times must
round-trip to the second and the zero time must stay "unset" (store NULL).
The three atomic operations must also be atomic *across processes* that
share the database: that is what makes the single-use code and the
refresh-token reuse detection hold under concurrent requests. In SQL:

```sql
-- TakeCode: capture the previous state, then mark used (one transaction)
SELECT ... FROM oauth_codes WHERE digest = $1 FOR UPDATE;
UPDATE oauth_codes SET used_at = $2 WHERE digest = $1 AND used_at IS NULL;

-- MarkRefreshUsed: true when a row changed
UPDATE oauth_tokens SET used_at = $2 WHERE id = $1 AND used_at IS NULL;
```

### Managed clients

For `WithManagedClients` implement the optional `ManagedClientStore`, together
with `GrantStore` (below) and, for confidential clients, `ClientSecretStore`.
Persist `Client.Managed`, and make `CountUnusedClients` and
`EvictOldestUnused` skip managed clients.

| Method | Notes |
| ------ | ----- |
| `InsertClient(c)` | **Atomic.** Never replaces: a taken ID is `ErrClientExists`. |
| `UpdateClient(c)` | Writes only `Name`, `URI`, `RedirectURIs`, `Scopes` and `NoRefresh`, never secrets or `LastUsedAt`, so it cannot restore a rotated secret. |
| `DeleteClient(id)` | `ErrNotFound` when nothing was deleted. Leave grants to the server. |
| `FindClients(filter)` | Newest first by `(CreatedAt, ID)`, strictly after the cursor; `Limit` defaults to 100, at most 1000. |

```sql
ALTER TABLE oauth_clients ADD COLUMN managed INTEGER NOT NULL DEFAULT 0 CHECK (managed IN (0, 1));

UPDATE oauth_clients SET name = $1, uri = $2, redirect_uris = $3, scopes = $4, no_refresh = $5
WHERE id = $6;
```

`InsertClient`, `UpdateClient` and `DeleteClient` have `Tx` forms. If your
database runs write transactions side by side (read committed, say), have
`ClientTx` lock the row, so that `DeleteClient` waits for a consent being
decided and then revokes its grant: `SELECT ... FOR KEY SHARE` on Postgres,
`FOR UPDATE` elsewhere. Do not use `FOR SHARE`: the decision then updates the
row (`MarkClientUsedTx`), so two concurrent ones deadlock. SQLite, with one
writer at a time, is unaffected.

On a store without `ClientSecretStore`, the `LastUsedAt` of a public managed
client stays zero.

### Grant administration

The optional [`GrantStore`](../grants.go) adds listing and revoking grants
across users, narrowed refreshes, grants without an end date and per-client
scope limits. Implementing it promises to persist `Client.Scopes`,
`Grant.LastUsedAt`, `Grant.RevokeReason` and `TokenRecord.Scope`, and to keep
grants with a zero `ExpiresAt` in `Purge`.

| Method | Notes |
| ------ | ----- |
| `FindGrants(filter)` | Newest first by `(CreatedAt, ID)`, strictly after the cursor; `Limit` defaults to 100, at most 1000. |
| `RevokeGrants(selector, reason, at)` | **Atomic.** Only grants not revoked yet change and are returned. Refuse an empty selector with `ErrInvalidOption`. |
| `TouchGrant(id, at)` | Sets only `LastUsedAt`, so it cannot undo a revocation. |

Their `Tx` forms run in the caller's transaction; a store without `TxStore`
returns `ErrTxUnsupported` from them. The server then revokes single grants
with `RevokeGrants`, so that the reason is recorded.

```sql
UPDATE oauth_grants SET revoked_at = $1, revoke_reason = $2
WHERE user_id = $3 AND revoked_at IS NULL
RETURNING id, user_id, client_id;

SELECT ... FROM oauth_grants
WHERE (created_at, id) < ($1, $2)          -- omit for the first page
ORDER BY created_at DESC, id DESC LIMIT $3;
```

Without `GrantStore`, a refresh cannot narrow the scope, `NoExpiry` and
`WithLastUse` are refused, and `FindGrants` and `RevokeGrants` return an error
wrapping `errors.ErrUnsupported`.

## Schema sketch

```sql
CREATE TABLE oauth_clients  (id TEXT PRIMARY KEY, name TEXT, uri TEXT, redirect_uris TEXT, no_refresh INTEGER,
                             auth_method TEXT, secret_digest BLOB, old_secret_digest BLOB, old_secret_expires_at BIGINT,
                             scopes TEXT, created_at BIGINT, last_used_at BIGINT,
                             managed INTEGER NOT NULL DEFAULT 0 CHECK (managed IN (0, 1)));
CREATE TABLE oauth_requests (digest BLOB PRIMARY KEY, data TEXT, expires_at BIGINT);
CREATE TABLE oauth_codes    (digest BLOB PRIMARY KEY, grant_id TEXT, client_id TEXT, redirect_uri TEXT, code_challenge TEXT,
                             created_at BIGINT, expires_at BIGINT, used_at BIGINT);
CREATE TABLE oauth_grants   (id TEXT PRIMARY KEY, user_id TEXT, client_id TEXT, client_name TEXT, resource TEXT, scopes TEXT,
                             payload TEXT, created_at BIGINT, expires_at BIGINT, revoked_at BIGINT,
                             last_used_at BIGINT, revoke_reason TEXT);
CREATE TABLE oauth_tokens   (digest BLOB PRIMARY KEY, id TEXT UNIQUE, kind TEXT, grant_id TEXT, created_at BIGINT,
                             expires_at BIGINT, used_at BIGINT, scope TEXT);
CREATE INDEX oauth_grants_user ON oauth_grants (user_id, created_at DESC);
CREATE INDEX oauth_clients_unused ON oauth_clients (created_at) WHERE last_used_at IS NULL AND managed = 0;
```

Add foreign keys with `ON DELETE CASCADE` from codes and tokens to grants if
your database supports them. The grant payload `S` is yours to serialize
(JSON is usual).

## Check your store

```go
func TestStore(t *testing.T) {
    oauthtest.Run(t, func(t *testing.T) oauth.Store[Access] {
        return newTestStore(t) // an empty store on a fresh schema
    }, func(i int) Access { return Access{Project: fmt.Sprint("p", i)} })
}
```

`oauthtest.Run` covers every method (those of `GrantStore` when the store has
them), the three atomic operations under
concurrency, the replay marker, ordering, idempotent revocation, purge rules
and context cancellation. For a `ClientSecretStore` it also checks hashed
secrets and rotation, and for a `ManagedClientStore` managed clients,
including that an update never restores a secret.

Racing two rotations finds a store that is not atomic only when they happen to
overlap. To have it found every time, give `Run` a store that also implements
`oauthtest.ClientUpdateHooker`, a test-only wrapper or method: it calls the
hook between reading and writing the client, inside the lock or transaction
that protects the two. Do the same in `UpdateClient` if it reads before it
writes.

```go
// In a _test.go file of the store's package.
func (s *Store) SetClientUpdateHook(hook func()) { s.hook = hook }

// In RotateClientSecret, MarkClientUsed and UpdateClient, after the read:
if s.hook != nil {
    s.hook()
}
```

A store that does each update in one statement, as above, has no such point
and need not implement it. An atomic store makes the suite wait one second per
scenario.

`Run` does not check transactions. For a `TxStore` also call `RunTx`, with a
querier in a transaction of your database (nil is a fake one, enough only for
a store that ignores it):

```go
oauthtest.RunTx(t, newTestStore, newTestTx, newAccess)
```

Rollback itself is for your own tests: run `DecideTx`, roll back, and check
that nothing stayed and the request can be decided again.

### Transactions

The optional [`TxStore`](../tx.go) lets the server write in one SQL
transaction, see [Transactions and audit](transactions.md). It embeds
`Store` and `ClientSecretStore` and adds a `...Tx(ctx, q, ...)` form of their
client, code, grant and token methods, `RequestTx` and `TakeRequestTx`.
`PutRequest`, `ListGrants` and the purges have none; `GrantStore` has its own
`Tx` methods. Writing each query once
against `Querier`, and calling it with the database or with `q`, keeps the two
forms the same. A method that is atomic because it opens a transaction of its
own must, in its Tx form, do the same statements in `q`'s.

## Digests and key rotation

Codes, tokens and handles are stored as digests from a `token.Hasher`. The
default is unkeyed SHA-256, enough for 256-bit random values. With
`token.NewHMAC` and `WithHasher`, a leaked table is useless without the key,
and rotating keys works like in `auth/token`: the first key is current, older
ones are tried at lookup. Write the digest the server gives you; never
re-hash it.
