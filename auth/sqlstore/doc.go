// Package sqlstore keeps the state of the go-x auth modules in SQLite,
// through [sqlitedb]: browser sessions, API tokens, OpenID Connect sign-in
// flows and credential backoff.
//
// # Stores
//
// Each constructor takes a [sqlitedb.DB] and returns a store that passes
// the conformance suite of the module it serves:
//
//   - [Sessions] is a [session.Store], [session.ScopeStore] and
//     [session.TxStore] (suite: sessiontest);
//   - [Tokens] is a [token.Store] and [token.TxStore] for any scope type
//     that encoding/json round-trips (suite: tokentest);
//   - [OIDCStates] is an [oidc.StateStore] with single-use [OIDCStateStore.Take]
//     (suite: oidctest);
//   - [Backoff] is a [ratelimit.BackoffStore] and [ratelimit.TxStore] whose
//     updates are atomic (suite: ratelimittest).
//
// The Tx methods write through the caller's [sqlitedb.Tx] (or any value
// with the three Querier methods), so a change commits or rolls back with
// the rest of the transaction. User accounts, recovery codes, identities
// and grants are not here: they are shaped by the application.
//
// # Schema
//
// [Install] creates the tables, or copy [Schema] into the service's own
// migrations. The table names (sessions, api_tokens, oidc_states,
// auth_backoff) are fixed. Times are Unix microseconds, 0 meaning "not set".
//
// # Wiring
//
//	db, _ := sqlitedb.Open(ctx, path)
//	_ = sqlstore.Install(ctx, db)
//	sessions, _ := session.NewManager(sqlstore.Sessions(db), session.WithHasher(kr.Hasher("session")))
//	tokens, _ := token.NewManager[Scope](format, sqlstore.Tokens[Scope](db), token.WithHasher(h))
//	backoff := ratelimit.NewBackoff(sqlstore.Backoff(db))
//
// # Purging
//
// Nothing in the stores deletes old rows by itself. Run [Purge] from a
// periodic job, or call the stores' own purge methods
// ([SessionStore.Purge], [TokenStore.Purge], [OIDCStateStore.Purge],
// [BackoffStore.Prune]).
//
// Purge deletes in batches of 1000 rows, each batch in its own write
// transaction, so a large backlog never holds the writer for long.
//
// # Concurrency
//
// Every store is safe for concurrent use. Writes go through the single
// writer connection of [sqlitedb.DB]; reads use its read pool.
package sqlstore
