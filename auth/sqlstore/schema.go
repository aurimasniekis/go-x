package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// ErrInvalidOption is returned for an invalid argument, such as a nil
// database given to [Install] or an invalid table name.
var ErrInvalidOption = errors.New("sqlstore: invalid option")

const schemaSessions = `CREATE TABLE IF NOT EXISTS auth_sessions (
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
`

const schemaAPITokens = `CREATE TABLE IF NOT EXISTS auth_api_tokens (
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
`

const schemaOIDCStates = `CREATE TABLE IF NOT EXISTS auth_oidc_states (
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
`

const schemaLoginThrottle = `CREATE TABLE IF NOT EXISTS auth_login_throttle (
    key             TEXT    NOT NULL PRIMARY KEY,
    failures        INTEGER NOT NULL,
    last_failure_at INTEGER NOT NULL,
    pending         INTEGER NOT NULL,
    last_attempt_at INTEGER NOT NULL,
    started         INTEGER NOT NULL
) STRICT;
`

// Schema is the SQL that creates the stores' tables under their default
// names. It is idempotent (every statement is IF NOT EXISTS) and holds
// several statements separated by semicolons: run it with [Install], or copy
// it into the service's own migrations and check the result with [Verify].
// For other table names use [SchemaFor] or [WithTables]. The tables are:
//
//   - auth_sessions, for [Sessions]: one row per browser session, keyed by
//     id and by the digest of the cookie token (the token itself is never
//     stored);
//   - auth_api_tokens, for [Tokens]: one row per token record, with the
//     lookup digest (NULL for secretless records), the public identifier
//     (NULL when there is none) and the scope as JSON;
//   - auth_oidc_states, for [OIDCStates]: one row per pending sign-in flow,
//     keyed by the digest of the state parameter;
//   - auth_login_throttle, for [Backoff]: one row per throttled key.
//
// It holds all four; [SchemaFor] with [WithStores] returns the SQL for some of
// them. The tables of the OAuth authorization server store are in
// [OAuthSchema].
//
// The tables are STRICT (SQLite 3.37 or newer) and the boolean columns have
// CHECK constraints. Every time is an INTEGER of Unix milliseconds in UTC in
// a column named *_at, and 0 means "not set" (never expires, never revoked,
// never seen).
const Schema = schemaSessions + schemaAPITokens + schemaOIDCStates + schemaLoginThrottle

// SchemaFor returns [Schema] with the table names (and the index names
// derived from them) of the [WithTables] option, limited to the tables of the
// [WithStores] option. It returns an error wrapping [ErrInvalidOption] for an
// invalid or duplicate name or an invalid WithStores.
func SchemaFor(opts ...Option) (string, error) {
	_, tables, err := resolveSpecs(opts)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, s := range tables {
		b.WriteString(s.ddl)
	}
	return b.String(), nil
}

// renameSchema replaces the default table names in ddl in one pass, so a
// custom name equal to another default name is not replaced again. It also
// renames the indexes, which are named <table>_<suffix>.
func renameSchema(ddl string, t Tables) string {
	return strings.NewReplacer(
		DefaultSessionsTable, t.Sessions,
		DefaultAPITokensTable, t.APITokens,
		DefaultOIDCStatesTable, t.OIDCStates,
		DefaultLoginThrottleTable, t.LoginThrottle,
		DefaultOAuthClientsTable, t.OAuthClients,
		DefaultOAuthRequestsTable, t.OAuthRequests,
		DefaultOAuthCodesTable, t.OAuthCodes,
		DefaultOAuthGrantsTable, t.OAuthGrants,
		DefaultOAuthTokensTable, t.OAuthTokens,
	).Replace(ddl)
}

// tableSpec is one table of the schema: its DDL (with indexes) and columns.
type tableSpec struct {
	name string
	ddl  string
	cols []sqlitedb.Column
}

func col(name, typ string, notNull bool) sqlitedb.Column {
	return sqlitedb.Column{Name: name, Type: typ, NotNull: notNull}
}

func pk(name, typ string) sqlitedb.Column {
	return sqlitedb.Column{Name: name, Type: typ, NotNull: true, PK: 1}
}

func specs(t Tables) []tableSpec {
	return []tableSpec{
		{t.Sessions, renameSchema(schemaSessions, t), []sqlitedb.Column{
			pk("id", "TEXT"), col("digest", "BLOB", true), col("csrf_secret", "BLOB", true),
			col("user_id", "TEXT", true), col("method", "TEXT", true), col("provider", "TEXT", true),
			col("scope", "TEXT", true), col("auth_at", "INTEGER", true), col("mfa_at", "INTEGER", true),
			col("limited", "INTEGER", true), col("created_at", "INTEGER", true), col("last_seen_at", "INTEGER", true),
			col("expires_at", "INTEGER", true), col("ip", "TEXT", true), col("user_agent", "TEXT", true),
			col("data", "TEXT", true), col("revoked_at", "INTEGER", true), col("revoke_reason", "TEXT", true),
		}},
		{t.APITokens, renameSchema(schemaAPITokens, t), []sqlitedb.Column{
			pk("id", "TEXT"), col("digest", "BLOB", false), col("name", "TEXT", true), col("owner_id", "TEXT", true),
			col("parent_id", "TEXT", true), col("purpose", "TEXT", true), col("hint", "TEXT", true),
			col("scope", "TEXT", true), col("cidrs", "TEXT", true), col("created_at", "INTEGER", true),
			col("expires_at", "INTEGER", true), col("last_used_at", "INTEGER", true), col("last_used_ip", "TEXT", true),
			col("revoked_at", "INTEGER", true), col("public_id", "TEXT", false),
		}},
		{t.OIDCStates, renameSchema(schemaOIDCStates, t), []sqlitedb.Column{
			pk("state_digest", "BLOB"), col("nonce_digest", "BLOB", true), col("binding_digest", "BLOB", true),
			col("verifier", "BLOB", true), col("provider_id", "TEXT", true), col("purpose", "TEXT", true),
			col("return_to", "TEXT", true), col("user_id", "TEXT", true), col("session_id", "TEXT", true),
			col("redirect_uri", "TEXT", true), col("reauth", "INTEGER", true), col("started_at", "INTEGER", true),
			col("expires_at", "INTEGER", true),
		}},
		{t.LoginThrottle, renameSchema(schemaLoginThrottle, t), []sqlitedb.Column{
			pk("key", "TEXT"), col("failures", "INTEGER", true), col("last_failure_at", "INTEGER", true),
			col("pending", "INTEGER", true), col("last_attempt_at", "INTEGER", true), col("started", "INTEGER", true),
		}},
	}
}

// Install creates the stores' tables (all four, or those of [WithStores]) in
// db, in one transaction, and checks them. A table that already exists under the same name with other columns
// (for example one from before times were stored in milliseconds, see the
// CHANGELOG) is not replaced or silently kept: Install fails with an error
// wrapping [sqlitedb.ErrSchemaMismatch] that names the differences. It is
// safe to call on every start. It returns [ErrInvalidOption] for a nil db, an
// invalid table name or an invalid [WithStores], and otherwise the database's error, wrapped.
func Install(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("sqlstore: install: nil database: %w", ErrInvalidOption)
	}
	_, tables, err := resolveSpecs(opts)
	if err != nil {
		return fmt.Errorf("sqlstore: install: %w", err)
	}
	return install(ctx, db, "install", tables)
}

// install creates and checks the tables in one transaction.
func install(ctx context.Context, db *sqlitedb.DB, op string, tables []tableSpec) error {
	err := db.Tx(ctx, "sqlstore."+strings.ReplaceAll(op, " ", "_"), func(tx *sqlitedb.Tx) error {
		for _, s := range tables {
			if err := sqlitedb.EnsureTable(ctx, tx, s.name, s.ddl, s.cols); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sqlstore: %s schema: %w", op, err)
	}
	return nil
}

// Verify checks that the stores' tables (all four, or those of [WithStores])
// exist in db with the columns of [Schema], for applications that copy the SQL into their own migrations. It
// returns nil when they match, an error wrapping [sqlitedb.ErrTableMissing] or
// [sqlitedb.ErrSchemaMismatch] naming the table and the differences
// otherwise, and an error wrapping [ErrInvalidOption] for a nil db, an
// invalid table name or an invalid WithStores. It compares column names, types, NOT NULL and the
// primary key, not CHECK constraints, foreign keys (REFERENCES ... ON DELETE ...),
// indexes or STRICT. So a foreign key that an application adds to a copied
// table, such as user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
// does not make Verify fail.
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("sqlstore: verify: nil database: %w", ErrInvalidOption)
	}
	_, tables, err := resolveSpecs(opts)
	if err != nil {
		return fmt.Errorf("sqlstore: verify: %w", err)
	}
	return verify(ctx, db, "verify", tables)
}

func verify(ctx context.Context, db *sqlitedb.DB, op string, tables []tableSpec) error {
	for _, s := range tables {
		if err := sqlitedb.VerifyTable(ctx, db.Read(), s.name, s.cols); err != nil {
			return fmt.Errorf("sqlstore: %s: %w", op, err)
		}
	}
	return nil
}
