// Package sqlstore keeps the state of the go-x auth modules in SQLite,
// through [sqlitedb]: browser sessions, API tokens, OpenID Connect sign-in
// flows, credential backoff and OAuth authorization server records.
//
// # Stores
//
// Each constructor takes a [sqlitedb.DB] and returns a store that passes
// the conformance suite of the module it serves:
//
//   - [Sessions] is a [session.Store], [session.ScopeStore],
//     [session.TxStore], [session.ReauthTxStore], [session.IDStore],
//     [session.RetentionStore] and [session.ReportTxStore] (suite:
//     sessiontest);
//   - [Tokens] is a [token.Store], [token.TxStore], [token.TxUpdater],
//     [token.PublicIDStore] and [token.TxRevokeReporter] for any scope type
//     that encoding/json round-trips (suite: tokentest);
//   - [OIDCStates] is an [oidc.StateStore] with single-use [OIDCStateStore.Take]
//     (suite: oidctest);
//   - [Backoff] is a [ratelimit.BackoffStore] and [ratelimit.TxStore] whose
//     updates are atomic (suite: ratelimittest);
//   - [OAuth] is an [oauth.Store], [oauth.ClientSecretStore], [oauth.TxStore],
//     [oauth.GrantStore], [oauth.ManagedClientStore],
//     [oauth.RefreshRepeatStore] and [oauth.RequestPurger] (suite:
//     oauthtest). Only digests of codes, tokens and client secrets are stored.
//
// The Tx methods write through the caller's [sqlitedb.Tx] (or any value
// with the three Querier methods), so a change commits or rolls back with
// the rest of the transaction. User accounts, recovery codes, identities
// and role grants are not here: they are shaped by the application.
//
// # Schema
//
// [Install] creates the tables (STRICT, in one transaction), or copy [Schema]
// into the service's own migrations and check them with [Verify]. The default
// names are auth_sessions, auth_api_tokens, auth_oidc_states and
// auth_login_throttle; [WithTables] sets other names and [SchemaFor] returns
// the SQL for them. Install fails with an error wrapping
// [sqlitedb.ErrSchemaMismatch] when a table of that name exists with other
// columns, instead of keeping it silently. Times are INTEGER Unix
// milliseconds in columns named *_at, 0 meaning "not set".
//
// An API token table from before the public_id column (v0.5 and earlier) is
// not changed by Install, which fails on it; run the migration in the README.
//
// An application that uses only some of the stores passes [WithStores] to
// [Install], [Verify] and [SchemaFor], and sets PurgeOptions.Stores (see
// [NewStoreSet]) for [Purge]; without them they cover all four.
//
// The five auth_oauth_* tables of [OAuth] are separate: [InstallOAuth],
// [OAuthSchema], [OAuthSchemaFor] and [VerifyOAuth] do for them what
// [Install], [Schema], [SchemaFor] and [Verify] do for the rest. OAuth tables
// from v0.9 and earlier lack columns and are not changed by InstallOAuth,
// which fails on them: stop, run the migrations in the README, start.
//
// # IDs
//
// Session and token record IDs are made by their managers. [NewSessionID]
// and [NewTokenID] make prefixed IDs ("ses_" / "tok_" followed by a
// lowercase ULID); pass them with session.WithIDFunc and token.WithIDFunc.
//
// # Wiring
//
//	db, _ := sqlitedb.Open(ctx, path)
//	_ = sqlstore.Install(ctx, db)
//	sessions, _ := session.NewManager(sqlstore.Sessions(db),
//		session.WithHasher(kr.Hasher("session")), session.WithIDFunc(sqlstore.NewSessionID))
//	tokens, _ := token.NewManager[Scope](format, sqlstore.Tokens[Scope](db),
//		token.WithHasher(h), token.WithIDFunc(sqlstore.NewTokenID))
//	backoff := ratelimit.NewBackoff(sqlstore.Backoff(db))
//
// # Purging
//
// Nothing in the stores deletes old rows by itself. Run [Purge] from a
// periodic job, or call the stores' own purge methods
// ([SessionStore.Purge], [TokenStore.Purge], [OIDCStateStore.Purge],
// [BackoffStore.Prune]). A session manager with session.WithRetention needs
// the same duration in PurgeOptions.SessionRetention. The OAuth tables are purged by
// [oauth.Server.Purge], not by [Purge].
//
// Purge deletes in batches of 1000 rows, each batch in its own write
// transaction, so a large backlog never holds the writer for long.
//
// # Concurrency
//
// Every store is safe for concurrent use. Writes go through the single
// writer connection of [sqlitedb.DB]; reads use its read pool.
//
// # Last-use writes
//
// Writes run in [sqlitedb.DB.Tx], which retries a busy database (up to
// sqlitedb.WithMaxAttempts times, each waiting up to the busy timeout). The
// last-use time is a convenience field written on the request path, so
// [SessionStore.Touch], [TokenStore.Touch], [OAuthStore.TouchGrant] and
// [OAuthStore.MarkClientUsed] are tried once instead and wait for the write
// lock for at most one busy timeout. A failure does not fail the request: the
// session and token managers report a failed Touch to their audit hook, and
// the oauth server ignores one outside a transaction. TouchGrantTx and
// MarkClientUsedTx are part of the caller's transaction, where the oauth
// server returns a failure.
package sqlstore
