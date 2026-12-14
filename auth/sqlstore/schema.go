package sqlstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// ErrInvalidOption is returned for an invalid argument, such as a nil
// database given to [Install].
var ErrInvalidOption = errors.New("sqlstore: invalid option")

// Schema is the SQL that creates the stores' tables. It is idempotent (every
// statement is IF NOT EXISTS) and holds several statements separated by
// semicolons: run it with [Install], or copy it into the service's own
// migrations. The table names are fixed:
//
//   - sessions, for [Sessions]: one row per browser session, keyed by id and
//     by the digest of the cookie token (the token itself is never stored);
//   - api_tokens, for [Tokens]: one row per token record, with the lookup
//     digest (NULL for secretless records) and the scope as JSON;
//   - oidc_states, for [OIDCStates]: one row per pending sign-in flow, keyed
//     by the digest of the state parameter;
//   - auth_backoff, for [Backoff]: one row per throttled key.
//
// Every time is an INTEGER of Unix microseconds in UTC, and 0 means "not
// set" (never expires, never revoked, never seen).
const Schema = `CREATE TABLE IF NOT EXISTS sessions (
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
`

// Install creates the stores' tables in db by running [Schema]. It is safe to
// call on every start. It returns [ErrInvalidOption] for a nil db, and
// otherwise the database's error, wrapped.
func Install(ctx context.Context, db *sqlitedb.DB) error {
	if db == nil {
		return fmt.Errorf("sqlstore: install: nil database: %w", ErrInvalidOption)
	}
	if _, err := db.Write().ExecContext(ctx, Schema); err != nil {
		return fmt.Errorf("sqlstore: install schema: %w", err)
	}
	return nil
}
