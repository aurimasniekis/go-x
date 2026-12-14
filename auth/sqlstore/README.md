# auth/sqlstore

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/sqlstore.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/sqlstore)

SQLite stores for auth/session, auth/token, auth/oidc flow state and ratelimit backoff: schema, Install and purge, through sqlitedb.

The auth modules ship in-memory stores only. A service that wants sessions,
API tokens, sign-in flows and login throttling to survive restarts and be
shared between processes needs the same four SQL stores every time; this
module is that code, checked by each module's own conformance suite.

| Constructor | Implements | Table |
| ----------- | ---------- | ----- |
| `Sessions(db)` | `session.Store`, `session.ScopeStore`, `session.TxStore` | `sessions` |
| `Tokens[S](db)` | `token.Store[S]`, `token.TxStore[S]` (scope stored as JSON) | `api_tokens` |
| `OIDCStates(db)` | `oidc.StateStore` (single-use `Take`) | `oidc_states` |
| `Backoff(db)` | `ratelimit.BackoffStore`, `ratelimit.TxStore` (atomic `Update`) | `auth_backoff` |

User accounts, recovery codes, identities and grants are not here: they are
shaped by the application (see [below](#application-tables)).

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/sqlstore@latest
```

## Usage

```go
db, err := sqlitedb.Open(ctx, path)
if err != nil { ... }
if err := sqlstore.Install(ctx, db); err != nil { ... } // or put sqlstore.Schema in your migrations

sessions, err := session.NewManager(sqlstore.Sessions(db),
    session.WithHasher(kr.Hasher("session")))
tokens, err := token.NewManager[Scope](format, sqlstore.Tokens[Scope](db),
    token.WithHasher(tokHasher))
oidcClient := oidc.NewClient(sqlstore.OIDCStates(db), oidcOptions...)
loginThrottle := ratelimit.NewBackoff(sqlstore.Backoff(db))
```

`kr.Hasher(...)` stands for any `session.Hasher` that keys the digests, such
as one built from a [keyring](../../keyring) key; the stores only ever see
digests. Without `WithHasher` the managers use an unkeyed hash.

The Tx methods (`CreateTx`, `InsertTx`, `UpdateTx`, ...) write through the
caller's `*sqlitedb.Tx`, so the manager's `...Tx` methods commit or roll back
with the rest of the transaction.

## Schema

`Install` runs this idempotent script; the table names are fixed. Every statement is `IF NOT EXISTS`, so `Install` keeps an existing table of another shape as it is and does not migrate it. To keep it
in your own migrations, copy `sqlstore.Schema` (the version below belongs to
this release; later releases only add `IF NOT EXISTS` objects or document a
migration in the changelog). Times are Unix microseconds, 0 meaning "not set".

```sql
CREATE TABLE IF NOT EXISTS sessions (
    id            TEXT    NOT NULL PRIMARY KEY,
    digest        BLOB    NOT NULL UNIQUE,
    csrf_secret   BLOB    NOT NULL,
    user_id       TEXT    NOT NULL,
    method        TEXT    NOT NULL,
    provider      TEXT    NOT NULL,
    scope         TEXT    NOT NULL,
    auth_us       INTEGER NOT NULL,
    mfa_us        INTEGER NOT NULL,
    limited       INTEGER NOT NULL,
    created_us    INTEGER NOT NULL,
    last_seen_us  INTEGER NOT NULL,
    expires_us    INTEGER NOT NULL,
    ip            TEXT    NOT NULL,
    user_agent    TEXT    NOT NULL,
    data          TEXT    NOT NULL,
    revoked_us    INTEGER NOT NULL,
    revoke_reason TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_user ON sessions (user_id, created_us);
CREATE INDEX IF NOT EXISTS sessions_scope ON sessions (scope) WHERE scope <> '';
CREATE TABLE IF NOT EXISTS api_tokens (
    id           TEXT    NOT NULL PRIMARY KEY,
    digest       BLOB    UNIQUE,
    name         TEXT    NOT NULL,
    owner_id     TEXT    NOT NULL,
    parent_id    TEXT    NOT NULL,
    purpose      TEXT    NOT NULL,
    hint         TEXT    NOT NULL,
    scope        TEXT    NOT NULL,
    cidrs        TEXT    NOT NULL,
    created_us   INTEGER NOT NULL,
    expires_us   INTEGER NOT NULL,
    last_used_us INTEGER NOT NULL,
    last_used_ip TEXT    NOT NULL,
    revoked_us   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS api_tokens_owner ON api_tokens (owner_id, created_us);
CREATE INDEX IF NOT EXISTS api_tokens_parent ON api_tokens (parent_id);
CREATE TABLE IF NOT EXISTS oidc_states (
    state_digest   BLOB    NOT NULL PRIMARY KEY,
    nonce_digest   BLOB    NOT NULL,
    binding_digest BLOB    NOT NULL,
    verifier       BLOB    NOT NULL,
    provider_id    TEXT    NOT NULL,
    purpose        TEXT    NOT NULL,
    return_to      TEXT    NOT NULL,
    user_id        TEXT    NOT NULL,
    session_id     TEXT    NOT NULL,
    redirect_uri   TEXT    NOT NULL,
    reauth         INTEGER NOT NULL,
    started_us     INTEGER NOT NULL,
    expires_us     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS oidc_states_expires ON oidc_states (expires_us);
CREATE TABLE IF NOT EXISTS auth_backoff (
    key             TEXT    NOT NULL PRIMARY KEY,
    failures        INTEGER NOT NULL,
    last_failure_us INTEGER NOT NULL,
    pending         INTEGER NOT NULL,
    last_attempt_us INTEGER NOT NULL,
    started         INTEGER NOT NULL
);
```

## Sensitive columns

`sessions.csrf_secret` and `oidc_states.verifier` (the PKCE code verifier) are
stored as given. Configure an `oidc.Sealer` (`oidc.WithSealer`) so that the
verifier reaches the store already sealed, and protect the database file
like any other secret.

## Purging

Nothing deletes old rows by itself. Run `sqlstore.Purge` from a periodic job,
for example every few minutes:

```go
rep, err := sqlstore.Purge(ctx, db, time.Now(), sqlstore.PurgeOptions{
    SessionIdle: session.DefaultIdle, // the idle timeout your manager uses
})
```

It deletes revoked and expired sessions (and, with `SessionIdle`, idle ones),
expired sign-in flows and backoff states older than the decay. API tokens are
kept unless `TokenGrace` is set. The per-store methods
`SessionStore.Purge`, `TokenStore.Purge`, `OIDCStateStore.Purge` and
`BackoffStore.Prune` do one table each. Every purge deletes in batches of
1000 rows, one write transaction per batch, so a large backlog never holds the
single writer for long. The sign-in flow table is filled by an
unauthenticated endpoint, so rate limit it and purge it often.

## Application tables

The accounts side depends on your application. This is a starting point (the
`authwebapp` example's first migration) for users, identities, recovery
codes and role grants:

```sql
-- Accounts. password_hash is empty for accounts that only sign in with SSO.
-- The TOTP secret is stored as given here; seal it before storing.
CREATE TABLE users (
    id             TEXT PRIMARY KEY,
    username       TEXT NOT NULL UNIQUE COLLATE NOCASE,
    password_hash  TEXT NOT NULL DEFAULT '',
    totp_secret    BLOB,
    totp_enabled   INTEGER NOT NULL DEFAULT 0,
    totp_last_step INTEGER NOT NULL DEFAULT 0,
    created_us     INTEGER NOT NULL
);

-- Links an account to an identity at an OIDC provider: (issuer, subject)
-- identifies the person, never the e-mail address.
CREATE TABLE identities (
    issuer     TEXT NOT NULL,
    subject    TEXT NOT NULL,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_us INTEGER NOT NULL,
    PRIMARY KEY (issuer, subject)
);

-- Keyed digests of the recovery codes; used_us is 0 until the code is used.
CREATE TABLE recovery_codes (
    id      INTEGER PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    digest  BLOB NOT NULL,
    used_us INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX recovery_codes_user ON recovery_codes (user_id);

-- Role grants read by auth/rbac: subject is a user ID, domain is "app".
CREATE TABLE grants (
    subject TEXT NOT NULL,
    role    TEXT NOT NULL,
    domain  TEXT NOT NULL,
    PRIMARY KEY (subject, role, domain)
);
```

## Concurrency

Every store is safe for concurrent use. Writes go through the single writer
connection of `sqlitedb`, reads through its read pool; the conformance suites
and the module's own tests run parallel `Authenticate` and backoff attempts
under the race detector.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
