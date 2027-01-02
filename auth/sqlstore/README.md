# auth/sqlstore

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/sqlstore.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/sqlstore)

SQLite stores for auth/session, auth/token, auth/oidc flow state, auth/oauth and ratelimit backoff: schema, Install and purge, through sqlitedb.

The auth modules ship in-memory stores only. A service that wants sessions,
API tokens, sign-in flows, login throttling or an authorization server to
survive restarts and be shared between processes needs the same SQL stores
every time; this module is that code, checked by each module's own conformance suite.

| Constructor | Implements | Table |
| ----------- | ---------- | ----- |
| `Sessions(db)` | `session.Store`, `session.ScopeStore`, `session.TxStore`, `session.ReauthTxStore`, `session.IDStore`, `session.RetentionStore`, `session.ReportStore`, `session.ReportTxStore` | `auth_sessions` |
| `Tokens[S](db)` | `token.Store[S]`, `token.TxStore[S]`, `token.TxUpdater[S]`, `token.PublicIDStore[S]`, `token.RevokeReporter[S]`, `token.TxRevokeReporter[S]` (scope stored as JSON) | `auth_api_tokens` |
| `OIDCStates(db)` | `oidc.StateStore` (single-use `Take`) | `auth_oidc_states` |
| `Backoff(db)` | `ratelimit.BackoffStore`, `ratelimit.TxStore` (atomic `Update`) | `auth_login_throttle` |
| `OAuth[S](db)` | `oauth.Store[S]`, `oauth.ClientSecretStore`, `oauth.TxStore[S]`, `oauth.GrantStore[S]`, `oauth.ManagedClientStore`, `oauth.RefreshRepeatStore`, `oauth.RequestPurger` (grant payload stored as JSON) | `auth_oauth_*` (five, see [OAuth](#oauth-authorization-server)) |

User accounts, recovery codes, identities and role grants are not here: they are
shaped by the application (see [below](#application-tables)).

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/sqlstore@latest
```

## Usage

```go
db, err := sqlitedb.Open(ctx, path)
if err != nil { ... }
if err := sqlstore.Install(ctx, db); err != nil { ... } // or put sqlstore.Schema in your migrations and call sqlstore.Verify

sessions, err := session.NewManager(sqlstore.Sessions(db),
    session.WithHasher(kr.Hasher("session")),
    session.WithIDFunc(sqlstore.NewSessionID)) // ses_<ulid>
tokens, err := token.NewManager[Scope](format, sqlstore.Tokens[Scope](db),
    token.WithHasher(tokHasher),
    token.WithIDFunc(sqlstore.NewTokenID)) // tok_<ulid>
oidcClient := oidc.NewClient(sqlstore.OIDCStates(db), oidcOptions...)
loginThrottle := ratelimit.NewBackoff(sqlstore.Backoff(db))
```

`kr.Hasher(...)` stands for any `session.Hasher` that keys the digests, such
as one built from a [keyring](../../keyring) key; the stores only ever see
digests. Without `WithHasher` the managers use an unkeyed hash.

The Tx methods (`CreateTx`, `InsertTx`, `UpdateTx`, ...) write through the
caller's `*sqlitedb.Tx`, so the manager's `...Tx` methods commit or roll back
with the rest of the transaction.

The session store supports the manager's optional features:
`Reauthenticate` (and `ReauthenticateTx`), `ValidateID`, `RevokeIDReport`
(and `RevokeIDReportTx`) and `session.WithRetention` (see
[Purging](#purging)). The token store keeps `Record.PublicID`, so a format
from `token.NewPublicIDFormat` and `FindByPublicID` work, and it backs
`RevokeReport` (and `RevokeReportTx`). Both revoke reports come from one
conditional `UPDATE`, so of concurrent calls exactly one is told that it
ended the session or token.

## Schema

`Install` creates these tables (or [some of them](#only-some-stores)) in one transaction. Every table is `STRICT`
(SQLite 3.37 or newer), boolean columns have `CHECK` constraints, and every
time is INTEGER **Unix milliseconds** in a column named `*_at`, 0 meaning
"not set". If a table of the same name already exists with other columns
(for example a database from before v0.2, see the migration below), `Install`
fails with an error wrapping `sqlitedb.ErrSchemaMismatch` that names the
differences, and creates nothing; it does not migrate or silently keep it.

To keep the SQL in your own migrations, copy `sqlstore.Schema` (the version
below belongs to this release) and call `sqlstore.Verify(ctx, db)` at start
or in a test: it checks the column names, types, NOT NULL flags and primary
keys of all four tables (or of the [selected ones](#only-some-stores)).
It does not check CHECK constraints, foreign keys (`REFERENCES ... ON DELETE ...`),
indexes or STRICT, so you can add those to the copied SQL. For example,
`user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE` on `auth_sessions` and
`owner_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE` on `auth_api_tokens`
still pass `Verify`.

### Only some stores

`Install`, `Verify` and `SchemaFor` cover all four tables by default. An
application that uses only some of the stores names them with `WithStores`:

```go
only := sqlstore.WithStores(sqlstore.StoreOIDCStates)
_ = sqlstore.Install(ctx, db, only) // creates auth_oidc_states, nothing else
_ = sqlstore.Verify(ctx, db, only)  // does not ask for the other tables
sql, _ := sqlstore.SchemaFor(only)  // the SQL for your migrations
states := sqlstore.OIDCStates(db)
```

The stores are `StoreSessions`, `StoreAPITokens`, `StoreOIDCStates` and
`StoreLoginThrottle`; `Schema` always holds all four. The OAuth tables have
their own functions (see [OAuth](#oauth-authorization-server)), which ignore
`WithStores`. `Purge` takes the same selection in `PurgeOptions.Stores`:

```go
rep, err := sqlstore.Purge(ctx, db, time.Now(), sqlstore.PurgeOptions{
    Stores: sqlstore.NewStoreSet(sqlstore.StoreOIDCStates),
})
```

### Other table names

```go
tables := sqlstore.WithTables(sqlstore.Tables{Sessions: "app_sessions"}) // empty fields keep the defaults
_ = sqlstore.Install(ctx, db, tables)
sessions := sqlstore.Sessions(db, tables)
sql, _ := sqlstore.SchemaFor(tables) // the SQL for your migrations; index names follow
```

Pass the same option to `Install`, `Verify`, every constructor, and (as
`PurgeOptions.Tables`) `Purge`.

### SQL

```sql
CREATE TABLE IF NOT EXISTS auth_sessions (
    id            TEXT    NOT NULL PRIMARY KEY,
    digest        BLOB    NOT NULL UNIQUE,
    csrf_secret   BLOB    NOT NULL,
    user_id       TEXT    NOT NULL,
    method        TEXT    NOT NULL,
    provider      TEXT    NOT NULL,
    scope         TEXT    NOT NULL,
    auth_at       INTEGER NOT NULL,
    mfa_at        INTEGER NOT NULL,
    limited       INTEGER NOT NULL CHECK (limited IN (0, 1)),
    created_at    INTEGER NOT NULL,
    last_seen_at  INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    ip            TEXT    NOT NULL,
    user_agent    TEXT    NOT NULL,
    data          TEXT    NOT NULL,
    revoked_at    INTEGER NOT NULL,
    revoke_reason TEXT    NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_sessions_user ON auth_sessions (user_id, created_at);
CREATE INDEX IF NOT EXISTS auth_sessions_scope ON auth_sessions (scope) WHERE scope <> '';
CREATE TABLE IF NOT EXISTS auth_api_tokens (
    id           TEXT    NOT NULL PRIMARY KEY,
    digest       BLOB    UNIQUE,
    name         TEXT    NOT NULL,
    owner_id     TEXT    NOT NULL,
    parent_id    TEXT    NOT NULL,
    purpose      TEXT    NOT NULL,
    hint         TEXT    NOT NULL,
    scope        TEXT    NOT NULL,
    cidrs        TEXT    NOT NULL,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL,
    last_used_ip TEXT    NOT NULL,
    revoked_at   INTEGER NOT NULL,
    public_id    TEXT
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS auth_api_tokens_public_id ON auth_api_tokens (public_id);
CREATE INDEX IF NOT EXISTS auth_api_tokens_owner ON auth_api_tokens (owner_id, created_at);
CREATE INDEX IF NOT EXISTS auth_api_tokens_parent ON auth_api_tokens (parent_id);
CREATE TABLE IF NOT EXISTS auth_oidc_states (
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
    reauth         INTEGER NOT NULL CHECK (reauth IN (0, 1)),
    started_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oidc_states_expires ON auth_oidc_states (expires_at);
CREATE TABLE IF NOT EXISTS auth_login_throttle (
    key             TEXT    NOT NULL PRIMARY KEY,
    failures        INTEGER NOT NULL,
    last_failure_at INTEGER NOT NULL,
    pending         INTEGER NOT NULL,
    last_attempt_at INTEGER NOT NULL,
    started         INTEGER NOT NULL
) STRICT;
```

### IDs

`sqlstore.NewSessionID` and `sqlstore.NewTokenID` make prefixed IDs: `ses_` or
`tok_` plus a lowercase ULID from one shared monotonic generator. The managers
make the IDs, so pass them with `session.WithIDFunc` and `token.WithIDFunc`
(as in the usage above). The `id` columns are plain TEXT: any ID a manager is
given (or an older plain ULID) is stored as is.

### Durability

`sqlitedb.Open` sets `PRAGMA synchronous` (default `NORMAL`, configurable with
its `WithSynchronous` option). With WAL, `NORMAL` can lose the last
transactions on power loss (not on a process crash) but never corrupts the
database; `FULL` makes every commit durable. For sessions and tokens
`NORMAL` is usually fine; choose `FULL` if a lost revocation after a power
failure is not acceptable.

### Migrating to the `public_id` column

The API token table of v0.5 and earlier has no `public_id` column, so
`Install` and `Verify` fail on it with `sqlitedb.ErrSchemaMismatch`. Run
once, before starting the new version (with [other table
names](#other-table-names), use yours, and name the index `<table>_public_id`):

```sql
BEGIN;
ALTER TABLE auth_api_tokens ADD COLUMN public_id TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS auth_api_tokens_public_id ON auth_api_tokens (public_id);
COMMIT;
```

Existing records keep a NULL `public_id`, and their tokens stay as they are.
Create the index as well as the column: `Verify` does not check indexes, and
without it two records could get the same identifier. Applications that do not
use the token store (see [only some stores](#only-some-stores)) have nothing
to run.

### Migrating from v0.1

Coming from v0.1, run this first and then the `public_id` migration above.

Run once, in a transaction, before starting the new version (for a database
created by v0.1 with the default names; adjust if you copied the SQL):

```sql
BEGIN;
ALTER TABLE sessions RENAME TO auth_sessions;
ALTER TABLE api_tokens RENAME TO auth_api_tokens;
ALTER TABLE oidc_states RENAME TO auth_oidc_states;
ALTER TABLE auth_backoff RENAME TO auth_login_throttle;
ALTER TABLE auth_sessions RENAME COLUMN auth_us TO auth_at;
ALTER TABLE auth_sessions RENAME COLUMN mfa_us TO mfa_at;
ALTER TABLE auth_sessions RENAME COLUMN created_us TO created_at;
ALTER TABLE auth_sessions RENAME COLUMN last_seen_us TO last_seen_at;
ALTER TABLE auth_sessions RENAME COLUMN expires_us TO expires_at;
ALTER TABLE auth_sessions RENAME COLUMN revoked_us TO revoked_at;
ALTER TABLE auth_api_tokens RENAME COLUMN created_us TO created_at;
ALTER TABLE auth_api_tokens RENAME COLUMN expires_us TO expires_at;
ALTER TABLE auth_api_tokens RENAME COLUMN last_used_us TO last_used_at;
ALTER TABLE auth_api_tokens RENAME COLUMN revoked_us TO revoked_at;
ALTER TABLE auth_oidc_states RENAME COLUMN started_us TO started_at;
ALTER TABLE auth_oidc_states RENAME COLUMN expires_us TO expires_at;
ALTER TABLE auth_login_throttle RENAME COLUMN last_failure_us TO last_failure_at;
ALTER TABLE auth_login_throttle RENAME COLUMN last_attempt_us TO last_attempt_at;
-- microseconds to milliseconds
UPDATE auth_sessions SET auth_at = auth_at / 1000, mfa_at = mfa_at / 1000, created_at = created_at / 1000,
  last_seen_at = last_seen_at / 1000, expires_at = expires_at / 1000, revoked_at = revoked_at / 1000;
UPDATE auth_api_tokens SET created_at = created_at / 1000, expires_at = expires_at / 1000,
  last_used_at = last_used_at / 1000, revoked_at = revoked_at / 1000;
UPDATE auth_oidc_states SET started_at = started_at / 1000, expires_at = expires_at / 1000;
UPDATE auth_login_throttle SET last_failure_at = last_failure_at / 1000, last_attempt_at = last_attempt_at / 1000;
COMMIT;
```

The tables stay non-STRICT after the renames (SQLite cannot add STRICT in
place); `Verify` and `Install` accept them, since they check columns. To get
STRICT and the CHECK constraints, create the new tables from `Schema` under
temporary names and `INSERT ... SELECT` the converted rows, or, for the
short-lived session, flow and throttle tables, drop the old ones and let
`Install` create them (everybody signs in again).

## OAuth authorization server

`OAuth[S](db)` keeps everything an [`auth/oauth`](../oauth) server records:
dynamically registered and managed clients (confidential ones too), pending
authorization requests, codes, grants, and access and refresh tokens. Only digests of
handles, codes, tokens and client secrets are stored.

Its tables are installed separately, so a service without an authorization
server does not get them:

```go
if err := sqlstore.InstallOAuth(ctx, db); err != nil { ... } // or sqlstore.OAuthSchema + sqlstore.VerifyOAuth
store := sqlstore.OAuth[Access](db)
srv, err := oauth.New[Access](store, oauth.WithIssuer("https://app.example.com"), oauth.WithDCR(0))
```

| Table | Rows |
| ----- | ---- |
| `auth_oauth_clients` | Registered and managed clients |
| `auth_oauth_requests` | Authorization requests waiting for a decision |
| `auth_oauth_codes` | Authorization codes, kept after use so a replay is recognized |
| `auth_oauth_grants` | What users approved; `payload` is your grant type as JSON |
| `auth_oauth_tokens` | Access and refresh tokens |

They follow the same rules as the other tables: `STRICT`, millisecond
`*_at` columns, renamable (`Tables.OAuthClients` and so on, with
`WithTables`; `OAuthSchemaFor` returns the SQL), and `InstallOAuth` fails
with `sqlitedb.ErrSchemaMismatch` on a table with other columns.

The store implements `oauth.TxStore`, so a change can commit or roll back
together with your own rows, such as an audit entry. Let the server open the
transaction, which also covers its HTTP handler:

```go
srv, err := oauth.New[Access](store,
    oauth.WithIssuer("https://app.example.com"), oauth.WithDCR(0),
    oauth.WithTransactor(func(ctx context.Context, name string, fn func(oauth.TxQuerier) error) error {
        return db.Tx(ctx, name, func(tx *sqlitedb.Tx) error { return fn(tx) })
    }),
    oauth.WithAuditTx(func(ctx context.Context, q oauth.TxQuerier, e oauth.Event) error {
        _, err := q.ExecContext(ctx, `INSERT INTO audit_events (type, user_id) VALUES (?, ?)`, e.Type, e.UserID)
        return err
    }))
```

Or pass a `*sqlitedb.Tx` to the server's Tx methods (`DecideTx`, `TokenTx`,
`RevokeTx`, `RevokeGrantTx`, `RevokeGrantsTx`, `RotateClientSecretTx`,
`CreateClientTx`, `UpdateClientTx`, `DeleteClientTx`); see
[transactions](../oauth/docs/transactions.md). Client authentication and its
backoff (`sqlstore.Backoff` on the same database works) stay outside the
transaction.

It behaves like `oauth.MemoryStore` and passes `oauthtest`. Code exchange
and refresh token use stay single use across processes sharing the database.
`MaxRequests` caps the pending requests (default 10000), since anyone can
create them. Clean up with `oauth.Server.Purge` from a periodic job;
`sqlstore.Purge` does not touch these tables. A grant without an end date
(`oauth.NoExpiry`) is kept until it is revoked, and managed clients are never
counted or evicted as unused.

### Repeated refresh tokens

The store implements `oauth.RefreshRepeatStore`, so a server can accept a used
refresh token again, for a client that lost the response:

```go
srv, err := oauth.New[Access](store,
    oauth.WithIssuer("https://app.example.com"), oauth.WithDCR(0),
    oauth.WithRefreshRepeat(time.Hour)) // off by default
```

Read what it changes for theft detection in
[setup](../oauth/docs/setup.md) and the
[threat model](../oauth/docs/threat-model.md) first, and give every process
that uses the database the same option. Limits of this store:

- Times are milliseconds, so a window's end and the 10 s overlap are compared
  at that precision.
- `MarkReplacementUsed`, which `Authenticate` calls when it first accepts a
  rotated access token with the option on, is a write transaction: it waits for
  the single writer, and is retried while the database is busy. Do not call
  `Authenticate` inside a write transaction on the same database.

### Migrating the OAuth tables (managed clients and grants)

Afterwards run the [repeated refresh tokens
migration](#migrating-the-oauth-tables-repeated-refresh-tokens) too.

The OAuth tables of v0.7 and earlier lack the columns for managed clients,
client scopes and grant details, so `InstallOAuth` and `VerifyOAuth` fail on
them with `sqlitedb.ErrSchemaMismatch`, naming the columns. The old version in
turn rejects the migrated tables, so **stop** every process that uses the
database, **migrate**, then **start** the new version. Run once (with [other
table names](#other-table-names), use yours, and name the indexes
`<clients table>_created`, `<grants table>_client` and
`<grants table>_created`):

```sql
BEGIN;
ALTER TABLE auth_oauth_clients ADD COLUMN managed INTEGER NOT NULL DEFAULT 0 CHECK (managed IN (0, 1));
ALTER TABLE auth_oauth_clients ADD COLUMN scopes TEXT NOT NULL DEFAULT '[]';
ALTER TABLE auth_oauth_grants ADD COLUMN last_used_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE auth_oauth_grants ADD COLUMN revoke_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE auth_oauth_tokens ADD COLUMN scope TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS auth_oauth_clients_created ON auth_oauth_clients (created_at, id);
CREATE INDEX IF NOT EXISTS auth_oauth_grants_client ON auth_oauth_grants (client_id, created_at, id);
CREATE INDEX IF NOT EXISTS auth_oauth_grants_created ON auth_oauth_grants (created_at, id);
COMMIT;
```

No table is rebuilt and no row changes: existing clients, grants and tokens
keep working. Going back means stopping again and dropping the five
columns. The old version treats managed clients as self-registered ones, which
it may evict, and purges grants without an end date as expired: delete or
revoke those first.

### Migrating the OAuth tables (repeated refresh tokens)

The OAuth tables of v0.9 and earlier lack the columns that
`oauth.WithRefreshRepeat` needs. **Everyone who stores OAuth data has to
migrate, with the option off too**: `InstallOAuth` and `VerifyOAuth` fail on the
old token table with `sqlitedb.ErrSchemaMismatch`, naming the columns, and the
store reads and writes them on every token. The old version in turn rejects the
migrated table, so **stop** every process that uses the database, **migrate**,
then **start** the new version. Coming from v0.7 or earlier, run the migration
above first. Run once (with [other table names](#other-table-names), use yours,
and name the index `<tokens table>_parent`):

```sql
BEGIN;
ALTER TABLE auth_oauth_tokens ADD COLUMN parent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE auth_oauth_tokens ADD COLUMN repeat_until INTEGER NOT NULL DEFAULT 0;
ALTER TABLE auth_oauth_tokens ADD COLUMN repeats INTEGER NOT NULL DEFAULT 0;
ALTER TABLE auth_oauth_tokens ADD COLUMN replacement_used_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE auth_oauth_tokens ADD COLUMN replacement_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS auth_oauth_tokens_parent ON auth_oauth_tokens (parent_id) WHERE kind = 'refresh' AND used_at = 0;
COMMIT;
```

To check the result, call `sqlstore.VerifyOAuth(ctx, db)` (with your
`WithTables`), or start the new version: `InstallOAuth` runs the same check. It
compares columns, not indexes, so look for the index yourself (the purge is
what it is for):

```sql
SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'auth_oauth_tokens_parent';
```

No row changes: existing tokens keep working, and one used before the
migration is never accepted again. Going back means stopping again, then
dropping the index and the five columns.

## Sensitive columns

`auth_sessions.csrf_secret` and `auth_oidc_states.verifier` (the PKCE code verifier) are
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
expired sign-in flows and backoff states older than the decay. If the session
manager uses `session.WithRetention`, pass the same duration as
`SessionRetention`: ended sessions are then deleted only that long after they
were revoked, expired or went idle. Without it `Purge` deletes revoked
sessions at once, whatever the manager's option says. API tokens are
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

### Last-use writes

Writes run in `sqlitedb`'s `Tx`, which retries a busy database (5 attempts by
default, each waiting up to the busy timeout). The last-use time is a
convenience field written on the request path, so `SessionStore.Touch`,
`TokenStore.Touch`, `OAuthStore.TouchGrant` and `OAuthStore.MarkClientUsed`
are best effort and tried **once**: while another process holds SQLite's write
lock, they wait at most one busy timeout.

- A failed `Touch` does not fail the request: `session.Manager` and
  `token.Manager` report it to their audit hook as `EventTouchFailed`, and a
  later request writes the time.
- `auth/oauth` ignores a failed `TouchGrant` or `MarkClientUsed`: a later
  use of the grant or approval of the client writes the time. Until then a new
  dynamic or managed client still counts as unused.
- `TouchGrantTx` and `MarkClientUsedTx` are unchanged: they are part of the
  caller's transaction, and `auth/oauth` returns their failure there.
- Waiting for this process's single writer connection, which other writes may
  hold, comes on top of the busy timeout; it ends with the request's context.
- Each is a single statement, not a `Tx`, so `sqlitedb.WithObserver` does not
  see it.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
