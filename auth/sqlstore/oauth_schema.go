package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

const schemaOAuthClients = `CREATE TABLE IF NOT EXISTS auth_oauth_clients (
    id                    TEXT    NOT NULL PRIMARY KEY,
    name                  TEXT    NOT NULL,
    uri                   TEXT    NOT NULL,
    redirect_uris         TEXT    NOT NULL,
    no_refresh            INTEGER NOT NULL CHECK (no_refresh IN (0, 1)),
    auth_method           TEXT    NOT NULL,
    secret_digest         BLOB,
    old_secret_digest     BLOB,
    old_secret_expires_at INTEGER NOT NULL,
    created_at            INTEGER NOT NULL,
    last_used_at          INTEGER NOT NULL,
    managed               INTEGER NOT NULL DEFAULT 0 CHECK (managed IN (0, 1)),
    scopes                TEXT    NOT NULL DEFAULT '[]'
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_clients_created ON auth_oauth_clients (created_at, id);
CREATE INDEX IF NOT EXISTS auth_oauth_clients_unused ON auth_oauth_clients (created_at, id) WHERE last_used_at = 0;
`

const schemaOAuthRequests = `CREATE TABLE IF NOT EXISTS auth_oauth_requests (
    digest         BLOB    NOT NULL PRIMARY KEY,
    client_id      TEXT    NOT NULL,
    client_name    TEXT    NOT NULL,
    client_uri     TEXT    NOT NULL,
    client_source  TEXT    NOT NULL,
    no_refresh     INTEGER NOT NULL CHECK (no_refresh IN (0, 1)),
    redirect_uri   TEXT    NOT NULL,
    state          TEXT    NOT NULL,
    code_challenge TEXT    NOT NULL,
    scopes         TEXT    NOT NULL,
    resource       TEXT    NOT NULL,
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_requests_expires ON auth_oauth_requests (expires_at);
`

const schemaOAuthCodes = `CREATE TABLE IF NOT EXISTS auth_oauth_codes (
    digest         BLOB    NOT NULL PRIMARY KEY,
    grant_id       TEXT    NOT NULL,
    client_id      TEXT    NOT NULL,
    redirect_uri   TEXT    NOT NULL,
    code_challenge TEXT    NOT NULL,
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL,
    used_at        INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_codes_expires ON auth_oauth_codes (expires_at);
`

const schemaOAuthGrants = `CREATE TABLE IF NOT EXISTS auth_oauth_grants (
    id            TEXT    NOT NULL PRIMARY KEY,
    client_id     TEXT    NOT NULL,
    client_name   TEXT    NOT NULL,
    user_id       TEXT    NOT NULL,
    resource      TEXT    NOT NULL,
    scopes        TEXT    NOT NULL,
    no_refresh    INTEGER NOT NULL CHECK (no_refresh IN (0, 1)),
    payload       TEXT    NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    revoked_at    INTEGER NOT NULL,
    last_used_at  INTEGER NOT NULL DEFAULT 0,
    revoke_reason TEXT    NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_grants_client ON auth_oauth_grants (client_id, created_at, id);
CREATE INDEX IF NOT EXISTS auth_oauth_grants_created ON auth_oauth_grants (created_at, id);
CREATE INDEX IF NOT EXISTS auth_oauth_grants_user ON auth_oauth_grants (user_id, created_at, id) WHERE revoked_at = 0;
CREATE INDEX IF NOT EXISTS auth_oauth_grants_expires ON auth_oauth_grants (expires_at);
CREATE INDEX IF NOT EXISTS auth_oauth_grants_revoked ON auth_oauth_grants (revoked_at) WHERE revoked_at <> 0;
`

const schemaOAuthTokens = `CREATE TABLE IF NOT EXISTS auth_oauth_tokens (
    digest              BLOB    NOT NULL PRIMARY KEY,
    id                  TEXT    NOT NULL UNIQUE,
    kind                TEXT    NOT NULL,
    grant_id            TEXT    NOT NULL,
    created_at          INTEGER NOT NULL,
    expires_at          INTEGER NOT NULL,
    used_at             INTEGER NOT NULL,
    scope               TEXT    NOT NULL DEFAULT '',
    parent_id           TEXT    NOT NULL DEFAULT '',
    repeat_until        INTEGER NOT NULL DEFAULT 0,
    repeats             INTEGER NOT NULL DEFAULT 0,
    replacement_used_at INTEGER NOT NULL DEFAULT 0,
    replacement_id      TEXT    NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_tokens_expires ON auth_oauth_tokens (expires_at);
CREATE INDEX IF NOT EXISTS auth_oauth_tokens_parent ON auth_oauth_tokens (parent_id) WHERE kind = 'refresh' AND used_at = 0;
`

// OAuthSchema is the SQL that creates the tables of [OAuth] under their
// default names. It is separate from [Schema]: only a service that runs an
// authorization server needs these tables. It is idempotent and holds
// several statements separated by semicolons: run it with [InstallOAuth], or
// copy it into the service's own migrations and check the result with
// [VerifyOAuth]. For other table names use [OAuthSchemaFor] or [WithTables].
// The tables are:
//
//   - auth_oauth_clients: dynamically registered and managed clients, with
//     the digests of the secrets of confidential ones;
//   - auth_oauth_requests: authorization requests waiting for a decision,
//     keyed by the digest of their handle;
//   - auth_oauth_codes: authorization codes, keyed by their digest;
//   - auth_oauth_grants: what users approved, with the payload as JSON;
//   - auth_oauth_tokens: access and refresh tokens, keyed by their digest.
//
// No table holds a code, token, handle or client secret, only digests. The
// tables are STRICT, and every time is an INTEGER of Unix milliseconds in UTC
// in a column named *_at, 0 meaning "not set".
const OAuthSchema = schemaOAuthClients + schemaOAuthRequests + schemaOAuthCodes + schemaOAuthGrants + schemaOAuthTokens

// OAuthSchemaFor returns [OAuthSchema] with the table names (and the index
// names derived from them) of the [WithTables] option. It returns an error
// wrapping [ErrInvalidOption] for an invalid or duplicate name.
func OAuthSchemaFor(opts ...Option) (string, error) {
	t, err := resolveTables(opts)
	if err != nil {
		return "", err
	}
	return renameSchema(OAuthSchema, t), nil
}

func oauthSpecs(t Tables) []tableSpec {
	return []tableSpec{
		{t.OAuthClients, renameSchema(schemaOAuthClients, t), []sqlitedb.Column{
			pk("id", "TEXT"), col("name", "TEXT", true), col("uri", "TEXT", true), col("redirect_uris", "TEXT", true),
			col("no_refresh", "INTEGER", true), col("auth_method", "TEXT", true), col("secret_digest", "BLOB", false),
			col("old_secret_digest", "BLOB", false), col("old_secret_expires_at", "INTEGER", true),
			col("created_at", "INTEGER", true), col("last_used_at", "INTEGER", true),
			col("managed", "INTEGER", true), col("scopes", "TEXT", true),
		}},
		{t.OAuthRequests, renameSchema(schemaOAuthRequests, t), []sqlitedb.Column{
			pk("digest", "BLOB"), col("client_id", "TEXT", true), col("client_name", "TEXT", true),
			col("client_uri", "TEXT", true), col("client_source", "TEXT", true), col("no_refresh", "INTEGER", true),
			col("redirect_uri", "TEXT", true), col("state", "TEXT", true), col("code_challenge", "TEXT", true),
			col("scopes", "TEXT", true), col("resource", "TEXT", true), col("created_at", "INTEGER", true),
			col("expires_at", "INTEGER", true),
		}},
		{t.OAuthCodes, renameSchema(schemaOAuthCodes, t), []sqlitedb.Column{
			pk("digest", "BLOB"), col("grant_id", "TEXT", true), col("client_id", "TEXT", true),
			col("redirect_uri", "TEXT", true), col("code_challenge", "TEXT", true), col("created_at", "INTEGER", true),
			col("expires_at", "INTEGER", true), col("used_at", "INTEGER", true),
		}},
		{t.OAuthGrants, renameSchema(schemaOAuthGrants, t), []sqlitedb.Column{
			pk("id", "TEXT"), col("client_id", "TEXT", true), col("client_name", "TEXT", true),
			col("user_id", "TEXT", true), col("resource", "TEXT", true), col("scopes", "TEXT", true),
			col("no_refresh", "INTEGER", true), col("payload", "TEXT", true), col("created_at", "INTEGER", true),
			col("expires_at", "INTEGER", true), col("revoked_at", "INTEGER", true),
			col("last_used_at", "INTEGER", true), col("revoke_reason", "TEXT", true),
		}},
		{t.OAuthTokens, renameSchema(schemaOAuthTokens, t), []sqlitedb.Column{
			pk("digest", "BLOB"), col("id", "TEXT", true), col("kind", "TEXT", true), col("grant_id", "TEXT", true),
			col("created_at", "INTEGER", true), col("expires_at", "INTEGER", true), col("used_at", "INTEGER", true),
			col("scope", "TEXT", true), col("parent_id", "TEXT", true), col("repeat_until", "INTEGER", true),
			col("repeats", "INTEGER", true), col("replacement_used_at", "INTEGER", true),
			col("replacement_id", "TEXT", true),
		}},
	}
}

// InstallOAuth creates the tables of [OAuth] in db, in one transaction, and
// checks them, like [Install] does for the other stores. A table that already
// exists under the same name with other columns is not replaced or silently
// kept: InstallOAuth fails with an error wrapping
// [sqlitedb.ErrSchemaMismatch] that names the differences (and, for missing
// columns, points to the README's migrations), and creates nothing. It is safe to call on every start. It returns [ErrInvalidOption]
// for a nil db or an invalid table name, and otherwise the database's error,
// wrapped.
func InstallOAuth(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("sqlstore: install oauth: nil database: %w", ErrInvalidOption)
	}
	t, err := resolveTables(opts)
	if err != nil {
		return fmt.Errorf("sqlstore: install oauth: %w", err)
	}
	return migrationHint(install(ctx, db, "install oauth", oauthSpecs(t)))
}

// VerifyOAuth checks that the tables of [OAuth] exist in db with the columns
// of [OAuthSchema], like [Verify] does for the other stores. It returns an
// error wrapping [sqlitedb.ErrTableMissing] or
// [sqlitedb.ErrSchemaMismatch], or [ErrInvalidOption] for a nil db or an
// invalid table name. A mismatch with missing columns points to the README's
// migrations. Like Verify, it compares column names, types, NOT NULL
// and the primary key only, not CHECK constraints, foreign keys
// (REFERENCES ... ON DELETE ...), indexes or STRICT.
func VerifyOAuth(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("sqlstore: verify oauth: nil database: %w", ErrInvalidOption)
	}
	t, err := resolveTables(opts)
	if err != nil {
		return fmt.Errorf("sqlstore: verify oauth: %w", err)
	}
	return migrationHint(verify(ctx, db, "verify oauth", oauthSpecs(t)))
}

// migrationHint adds where to find the migrations to the error for a table
// that lacks columns, which is what an older version's tables look like.
func migrationHint(err error) error {
	if !errors.Is(err, sqlitedb.ErrSchemaMismatch) || !strings.Contains(err.Error(), "missing column") {
		return err
	}
	return fmt.Errorf(`%w (to upgrade older OAuth tables, stop every process that uses the database and run `+
		`the migrations under "Migrating the OAuth tables" in the auth/sqlstore README)`, err)
}
