package oauthclient

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned (wrapped) by [Install] and [Verify]. They are the sqlitedb
// errors, so a check against either package works.
var (
	// ErrTableMissing means a table of the store does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means a table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)

const (
	defaultConnectionsTable = "auth_oauthclient_connections"
	defaultFlowsTable       = "auth_oauthclient_flows"
)

const schemaConnections = `CREATE TABLE IF NOT EXISTS auth_oauthclient_connections (
    provider      TEXT    NOT NULL,
    owner         TEXT    NOT NULL,
    rev           TEXT    NOT NULL,
    state         TEXT    NOT NULL CHECK (state IN ('connected', 'reauth_required')),
    reauth_reason TEXT    NOT NULL,
    token_type    TEXT    NOT NULL,
    scopes        TEXT    NOT NULL,
    access_token  BLOB,
    refresh_token BLOB,
    expires_at    INTEGER NOT NULL,
    connected_at  INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL,
    PRIMARY KEY (provider, owner)
) STRICT;
`

const schemaFlows = `CREATE TABLE IF NOT EXISTS auth_oauthclient_flows (
    provider     TEXT    NOT NULL,
    state_digest BLOB    NOT NULL,
    owner        TEXT    NOT NULL,
    verifier     BLOB    NOT NULL,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    PRIMARY KEY (provider, state_digest)
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauthclient_flows_expires ON auth_oauthclient_flows (expires_at);
`

// Schema is the SQL that creates the tables of [SQLiteStore] under their
// default names, auth_oauthclient_connections and auth_oauthclient_flows. It
// is idempotent: run it with [Install], or put it in a migration and check
// the result with [Verify]. For other names use [SchemaFor].
//
// Both tables are STRICT and every time is an INTEGER of Unix milliseconds
// in UTC, 0 meaning "not set". The token and verifier columns hold sealed
// values only.
const Schema = schemaConnections + schemaFlows

// Tables names the tables of a [SQLiteStore]. An empty field means the
// default name. Names must be plain identifiers (letters, digits and
// underscores, not starting with a digit) of at most 64 bytes, and differ.
type Tables struct {
	// Connections is the table of accounts.
	Connections string
	// Flows is the table of pending authorizations.
	Flows string
}

// SQLiteOption configures [NewSQLiteStore], [Install], [Verify] and
// [SchemaFor].
type SQLiteOption func(*Tables)

// WithTables sets the table names; empty fields keep the defaults. Give the
// same option to every call that touches the tables.
func WithTables(t Tables) SQLiteOption {
	return func(c *Tables) {
		if t.Connections != "" {
			c.Connections = t.Connections
		}
		if t.Flows != "" {
			c.Flows = t.Flows
		}
	}
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

func resolveTables(opts []SQLiteOption) (Tables, error) {
	t := Tables{Connections: defaultConnectionsTable, Flows: defaultFlowsTable}
	for _, o := range opts {
		if o != nil {
			o(&t)
		}
	}
	for _, n := range []string{t.Connections, t.Flows} {
		if !identRE.MatchString(n) {
			return t, fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalidOption, n)
		}
	}
	if strings.EqualFold(t.Connections, t.Flows) {
		return t, fmt.Errorf("%w: both tables are named %q", ErrInvalidOption, t.Flows)
	}
	return t, nil
}

func (t Tables) replacer() *strings.Replacer {
	return strings.NewReplacer(defaultConnectionsTable, t.Connections, defaultFlowsTable, t.Flows)
}

// SchemaFor returns [Schema] for the table names of opts; index names follow.
// It returns an error wrapping [ErrInvalidOption] for an invalid name.
func SchemaFor(opts ...SQLiteOption) (string, error) {
	t, err := resolveTables(opts)
	if err != nil {
		return "", err
	}
	return t.replacer().Replace(Schema), nil
}

//nolint:gochecknoglobals // read-only table descriptions
var (
	connectionColumns = []sqlitedb.Column{
		{Name: "provider", Type: "TEXT", NotNull: true, PK: 1},
		{Name: "owner", Type: "TEXT", NotNull: true, PK: 2},
		{Name: "rev", Type: "TEXT", NotNull: true},
		{Name: "state", Type: "TEXT", NotNull: true},
		{Name: "reauth_reason", Type: "TEXT", NotNull: true},
		{Name: "token_type", Type: "TEXT", NotNull: true},
		{Name: "scopes", Type: "TEXT", NotNull: true},
		{Name: "access_token", Type: "BLOB"},
		{Name: "refresh_token", Type: "BLOB"},
		{Name: "expires_at", Type: "INTEGER", NotNull: true},
		{Name: "connected_at", Type: "INTEGER", NotNull: true},
		{Name: "updated_at", Type: "INTEGER", NotNull: true},
	}
	flowColumns = []sqlitedb.Column{
		{Name: "provider", Type: "TEXT", NotNull: true, PK: 1},
		{Name: "state_digest", Type: "BLOB", NotNull: true, PK: 2},
		{Name: "owner", Type: "TEXT", NotNull: true},
		{Name: "verifier", Type: "BLOB", NotNull: true},
		{Name: "created_at", Type: "INTEGER", NotNull: true},
		{Name: "expires_at", Type: "INTEGER", NotNull: true},
	}
)

// Install creates the store's tables and verifies them, in one transaction.
// It is safe to call on every start. A table of the same name with other
// columns, or one that is not STRICT, returns an error wrapping
// [ErrSchemaMismatch] and nothing is changed. A nil db or invalid table name
// returns an error wrapping [ErrInvalidOption].
func Install(ctx context.Context, db *sqlitedb.DB, opts ...SQLiteOption) error {
	if db == nil {
		return fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	t, err := resolveTables(opts)
	if err != nil {
		return err
	}
	r := t.replacer()
	err = db.Tx(ctx, "oauthclient.install", func(tx *sqlitedb.Tx) error {
		if err := sqlitedb.EnsureTable(ctx, tx, t.Connections, r.Replace(schemaConnections), connectionColumns); err != nil {
			return err
		}
		if err := sqlitedb.EnsureTable(ctx, tx, t.Flows, r.Replace(schemaFlows), flowColumns); err != nil {
			return err
		}
		return checkStrict(ctx, tx, t)
	})
	if err != nil {
		return fmt.Errorf("oauthclient: install: %w", err)
	}
	return nil
}

// Verify checks that the tables exist with the columns of [Schema] and are
// STRICT, for apps that copy the SQL into their own migrations. It returns an
// error wrapping [ErrTableMissing], [ErrSchemaMismatch] or, for a nil db or
// invalid table name, [ErrInvalidOption].
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...SQLiteOption) error {
	if db == nil {
		return fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	t, err := resolveTables(opts)
	if err != nil {
		return err
	}
	err = db.ReadTx(ctx, "oauthclient.verify", func(tx *sqlitedb.Tx) error {
		if err := sqlitedb.VerifyTable(ctx, tx, t.Connections, connectionColumns); err != nil {
			return err
		}
		if err := sqlitedb.VerifyTable(ctx, tx, t.Flows, flowColumns); err != nil {
			return err
		}
		return checkStrict(ctx, tx, t)
	})
	if err != nil {
		return fmt.Errorf("oauthclient: verify: %w", err)
	}
	return nil
}

func checkStrict(ctx context.Context, tx *sqlitedb.Tx, t Tables) error {
	for _, n := range []string{t.Connections, t.Flows} {
		var strict int
		err := tx.QueryRowContext(ctx, "SELECT strict FROM pragma_table_list(?) WHERE schema = 'main'", n).Scan(&strict)
		if err != nil {
			return fmt.Errorf("table %q: read strict flag: %w", n, err)
		}
		if strict == 0 {
			return fmt.Errorf("%w: table %q is not STRICT", ErrSchemaMismatch, n)
		}
	}
	return nil
}

// SQLiteStore is a [Store] in a SQLite database opened with sqlitedb. Create
// it with [NewSQLiteStore]; the zero value is not usable. It is safe for
// concurrent use. Times are stored in milliseconds.
type SQLiteStore struct {
	db *sqlitedb.DB
	t  Tables
}

var _ Store = (*SQLiteStore)(nil)

// NewSQLiteStore returns a store over db, whose tables must exist (see
// [Install] and [Schema]). It returns an error wrapping [ErrInvalidOption]
// for a nil db or an invalid table name.
func NewSQLiteStore(db *sqlitedb.DB, opts ...SQLiteOption) (*SQLiteStore, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	t, err := resolveTables(opts)
	if err != nil {
		return nil, err
	}
	return &SQLiteStore{db: db, t: t}, nil
}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return sqlitedb.Millis(t)
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return sqlitedb.FromMillis(ms)
}

func (s *SQLiteStore) write(ctx context.Context, name string, fn func(tx *sqlitedb.Tx) error) error {
	if err := s.db.Tx(ctx, name, fn); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

const connectionFields = `rev, state, reauth_reason, token_type, scopes, access_token, refresh_token,
	expires_at, connected_at, updated_at`

func connectionValues(r Record) ([]any, error) {
	scopes, err := json.Marshal(r.Scopes)
	if err != nil {
		return nil, fmt.Errorf("encode scopes: %w", err)
	}
	return []any{
		r.Rev, string(r.State), r.ReauthReason, r.TokenType, string(scopes), r.AccessToken, r.RefreshToken,
		millis(r.ExpiresAt), millis(r.ConnectedAt), millis(r.UpdatedAt),
	}, nil
}

// Get implements [Store].
func (s *SQLiteStore) Get(ctx context.Context, provider, owner string) (Record, error) {
	var r Record
	err := s.db.ReadTx(ctx, "oauthclient.get", func(tx *sqlitedb.Tx) error {
		r = Record{Provider: provider, Owner: owner}
		var (
			state, scopes               string
			expires, connected, updated int64
		)
		err := tx.QueryRowContext(ctx, `SELECT `+connectionFields+` FROM `+s.t.Connections+
			` WHERE provider = ? AND owner = ?`, provider, owner).
			Scan(&r.Rev, &state, &r.ReauthReason, &r.TokenType, &scopes, &r.AccessToken, &r.RefreshToken,
				&expires, &connected, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotConnected
		}
		if err != nil {
			return fmt.Errorf("scan: %w", err)
		}
		if err := json.Unmarshal([]byte(scopes), &r.Scopes); err != nil {
			return fmt.Errorf("decode scopes: %w", err)
		}
		r.State = State(state)
		r.ExpiresAt, r.ConnectedAt, r.UpdatedAt = fromMillis(expires), fromMillis(connected), fromMillis(updated)
		return nil
	})
	if err != nil {
		return Record{}, fmt.Errorf("oauthclient.get: %w", err)
	}
	return r, nil
}

// Put implements [Store].
func (s *SQLiteStore) Put(ctx context.Context, r Record) error {
	v, err := connectionValues(r)
	if err != nil {
		return err
	}
	return s.write(ctx, "oauthclient.put", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO `+s.t.Connections+` (provider, owner, `+connectionFields+
			`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append([]any{r.Provider, r.Owner}, v...)...)
		return err
	})
}

// Replace implements [Store] as one UPDATE.
func (s *SQLiteStore) Replace(ctx context.Context, r Record, oldRev string) error {
	v, err := connectionValues(r)
	if err != nil {
		return err
	}
	return s.write(ctx, "oauthclient.replace", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE `+s.t.Connections+` SET (`+connectionFields+
			`) = (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) WHERE provider = ? AND owner = ? AND rev = ?`,
			append(v, r.Provider, r.Owner, oldRev)...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			return ErrConflict
		}
		return nil
	})
}

// Delete implements [Store].
func (s *SQLiteStore) Delete(ctx context.Context, provider, owner string) error {
	return s.write(ctx, "oauthclient.delete", func(tx *sqlitedb.Tx) error {
		for _, table := range []string{s.t.Connections, s.t.Flows} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE provider = ? AND owner = ?`, provider, owner); err != nil {
				return err
			}
		}
		return nil
	})
}

// PutFlow implements [Store].
func (s *SQLiteStore) PutFlow(ctx context.Context, f Flow) error {
	return s.write(ctx, "oauthclient.put_flow", func(tx *sqlitedb.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+s.t.Flows+` WHERE expires_at < ?`, millis(f.CreatedAt)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO `+s.t.Flows+
			` (provider, state_digest, owner, verifier, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
			f.Provider, f.StateDigest, f.Owner, f.Verifier, millis(f.CreatedAt), millis(f.ExpiresAt))
		return err
	})
}

// TakeFlow implements [Store] as one DELETE ... RETURNING.
func (s *SQLiteStore) TakeFlow(ctx context.Context, provider string, stateDigest []byte) (Flow, error) {
	var f Flow
	err := s.write(ctx, "oauthclient.take_flow", func(tx *sqlitedb.Tx) error {
		f = Flow{Provider: provider, StateDigest: stateDigest}
		var created, expires int64
		err := tx.QueryRowContext(ctx, `DELETE FROM `+s.t.Flows+
			` WHERE provider = ? AND state_digest = ? RETURNING owner, verifier, created_at, expires_at`,
			provider, stateDigest).Scan(&f.Owner, &f.Verifier, &created, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidState
		}
		if err != nil {
			return fmt.Errorf("scan: %w", err)
		}
		f.CreatedAt, f.ExpiresAt = fromMillis(created), fromMillis(expires)
		return nil
	})
	if err != nil {
		return Flow{}, err
	}
	return f, nil
}
