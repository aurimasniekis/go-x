package webhook

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Default table names used by [Schema], [Install] and [New].
const (
	DefaultEndpointsTable  = "webhook_endpoints"
	DefaultEventsTable     = "webhook_events"
	DefaultDeliveriesTable = "webhook_deliveries"
	DefaultAttemptsTable   = "webhook_attempts"
)

const schemaEndpoints = `CREATE TABLE IF NOT EXISTS webhook_endpoints (
    id                  TEXT    PRIMARY KEY,
    url                 TEXT    NOT NULL,
    description         TEXT    NOT NULL,
    events              TEXT    NOT NULL,
    secret              BLOB    NOT NULL,
    previous_secret     BLOB,
    previous_expires_at INTEGER NOT NULL DEFAULT 0,
    disabled_at         INTEGER NOT NULL DEFAULT 0,
    pace                TEXT    NOT NULL DEFAULT 'new',
    claim_seq           INTEGER NOT NULL DEFAULT 0,
    timeout_ms          INTEGER NOT NULL DEFAULT 0,
    max_attempts        INTEGER NOT NULL DEFAULT 0,
    version             INTEGER NOT NULL,
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL
) STRICT;
`

const schemaEvents = `CREATE TABLE IF NOT EXISTS webhook_events (
    id         TEXT    PRIMARY KEY,
    type       TEXT    NOT NULL,
    body       BLOB    NOT NULL,
    created_at INTEGER NOT NULL
) STRICT;
`

const schemaDeliveries = `CREATE TABLE IF NOT EXISTS webhook_deliveries (
    id               TEXT    PRIMARY KEY,
    event_id         TEXT    NOT NULL REFERENCES webhook_events (id) ON DELETE CASCADE,
    endpoint_id      TEXT    NOT NULL REFERENCES webhook_endpoints (id) ON DELETE CASCADE,
    state            TEXT    NOT NULL CHECK (state IN ('pending','sending','succeeded','failed')),
    attempts         INTEGER NOT NULL,
    next_at          INTEGER NOT NULL,
    lease_expires_at INTEGER NOT NULL DEFAULT 0,
    lease_token      TEXT    NOT NULL DEFAULT '',
    last_status      INTEGER NOT NULL DEFAULT 0,
    last_error       TEXT    NOT NULL DEFAULT '',
    created_at       INTEGER NOT NULL,
    finished_at      INTEGER NOT NULL DEFAULT 0,
    UNIQUE (event_id, endpoint_id)
) STRICT;
CREATE INDEX IF NOT EXISTS webhook_deliveries_pending ON webhook_deliveries (endpoint_id, next_at) WHERE state = 'pending';
CREATE INDEX IF NOT EXISTS webhook_deliveries_finished ON webhook_deliveries (finished_at) WHERE finished_at > 0;
CREATE INDEX IF NOT EXISTS webhook_deliveries_endpoint ON webhook_deliveries (endpoint_id, id);
CREATE INDEX IF NOT EXISTS webhook_deliveries_state ON webhook_deliveries (state, id);
`

const schemaAttempts = `CREATE TABLE IF NOT EXISTS webhook_attempts (
    id          TEXT    PRIMARY KEY,
    delivery_id TEXT    NOT NULL REFERENCES webhook_deliveries (id) ON DELETE CASCADE,
    started_at  INTEGER NOT NULL,
    duration_ms INTEGER NOT NULL,
    status      INTEGER NOT NULL,
    error       TEXT    NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS webhook_attempts_delivery ON webhook_attempts (delivery_id);
`

// Schema creates the four default tables and their indexes, in the SQLite
// dialect. It is idempotent: put it in a migration, or use [Install], which
// also checks the result. The tables are STRICT, times are Unix milliseconds
// and 0 means not set. The foreign keys cascade deletes, so the connection
// needs "PRAGMA foreign_keys = ON", which sqlitedb sets. Index names are the
// table name plus a suffix. For other table names use [SchemaFor].
const Schema = schemaEndpoints + schemaEvents + schemaDeliveries + schemaAttempts

// Querier is the part of *sql.DB, *sql.Tx, *sql.Conn and sqlitedb.Tx that
// this package uses. A method given one never begins or commits.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// TxQuerier is a [Querier] that can defer work until its transaction
// commits. sqlitedb.Tx satisfies it.
type TxQuerier interface {
	Querier
	AfterCommit(f func())
}

// Tables names the four tables. An empty field means its default. Its methods
// are the table-name aware forms of [Install] and [VerifySchema]; give the same
// value to [New] with [WithTables]. Every name must be a plain SQL identifier
// and differ from the others.
type Tables struct {
	Endpoints, Events, Deliveries, Attempts string
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// resolve fills the defaults and checks the names.
func (t Tables) resolve() (Tables, error) {
	seen := map[string]bool{}
	for _, f := range []struct {
		name *string
		def  string
	}{
		{&t.Endpoints, DefaultEndpointsTable},
		{&t.Events, DefaultEventsTable},
		{&t.Deliveries, DefaultDeliveriesTable},
		{&t.Attempts, DefaultAttemptsTable},
	} {
		if *f.name == "" {
			*f.name = f.def
		}
		if !identRE.MatchString(*f.name) {
			return t, fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalidOption, *f.name)
		}
		if seen[strings.ToLower(*f.name)] {
			return t, fmt.Errorf("%w: table name %q is used twice", ErrInvalidOption, *f.name)
		}
		seen[strings.ToLower(*f.name)] = true
	}
	return t, nil
}

// rename replaces the default table names in ddl.
func (t Tables) rename(ddl string) string {
	return strings.NewReplacer(
		DefaultEndpointsTable, t.Endpoints,
		DefaultEventsTable, t.Events,
		DefaultDeliveriesTable, t.Deliveries,
		DefaultAttemptsTable, t.Attempts,
	).Replace(ddl)
}

// SchemaFor returns [Schema] for the tables named by t. It returns an error
// wrapping [ErrInvalidOption] for an unusable name.
func SchemaFor(t Tables) (string, error) {
	t, err := t.resolve()
	if err != nil {
		return "", err
	}
	return t.rename(Schema), nil
}

type tableSpec struct {
	name, ddl string
	columns   []sqlitedb.Column
}

func (t Tables) specs() []tableSpec {
	text := func(n string) sqlitedb.Column { return sqlitedb.Column{Name: n, Type: "TEXT", NotNull: true} }
	num := func(n string) sqlitedb.Column { return sqlitedb.Column{Name: n, Type: "INTEGER", NotNull: true} }
	blob := func(n string) sqlitedb.Column { return sqlitedb.Column{Name: n, Type: "BLOB", NotNull: true} }
	id := sqlitedb.Column{Name: "id", Type: "TEXT", PK: 1}
	return []tableSpec{
		{t.Endpoints, t.rename(schemaEndpoints), []sqlitedb.Column{
			id, text("url"), text("description"), text("events"), blob("secret"),
			{Name: "previous_secret", Type: "BLOB"},
			num("previous_expires_at"), num("disabled_at"), text("pace"), num("claim_seq"), num("timeout_ms"), num("max_attempts"),
			num("version"), num("created_at"), num("updated_at"),
		}},
		{t.Events, t.rename(schemaEvents), []sqlitedb.Column{id, text("type"), blob("body"), num("created_at")}},
		{t.Deliveries, t.rename(schemaDeliveries), []sqlitedb.Column{
			id, text("event_id"), text("endpoint_id"), text("state"), num("attempts"), num("next_at"),
			num("lease_expires_at"), text("lease_token"), num("last_status"), text("last_error"),
			num("created_at"), num("finished_at"),
		}},
		{t.Attempts, t.rename(schemaAttempts), []sqlitedb.Column{
			id, text("delivery_id"), num("started_at"), num("duration_ms"), num("status"), text("error"),
		}},
	}
}

// Install creates the default tables and indexes and verifies the tables. It
// is idempotent. When a table of one of the names exists with other columns,
// or without STRICT, it returns an error wrapping [ErrSchemaMismatch]. Pass
// the writer pool, or a transaction to make the install atomic.
// [Tables.Install] takes other names.
func Install(ctx context.Context, q Querier) error { return Tables{}.Install(ctx, q) }

// Install is [Install] for the tables named by t. It returns an error
// wrapping [ErrInvalidOption] for a nil q or an unusable name.
func (t Tables) Install(ctx context.Context, q Querier) error {
	if q == nil {
		return fmt.Errorf("webhook: install: %w: nil querier", ErrInvalidOption)
	}
	t, err := t.resolve()
	if err != nil {
		return err
	}
	for _, s := range t.specs() {
		if err := sqlitedb.EnsureTable(ctx, q, s.name, s.ddl, s.columns); err != nil {
			return fmt.Errorf("webhook: install: %w", err)
		}
		if err := checkStrict(ctx, q, s.name); err != nil {
			return fmt.Errorf("webhook: install: %w", err)
		}
	}
	return nil
}

// VerifySchema checks that the default tables exist with the columns of
// [Schema] and are STRICT, for apps that copy [Schema] into their own
// migrations. It returns an error wrapping [ErrTableMissing] or
// [ErrSchemaMismatch], or a database error. [Tables.Verify] takes other
// names. ([Verify] checks a request signature.)
func VerifySchema(ctx context.Context, q Querier) error { return Tables{}.Verify(ctx, q) }

// Verify is [VerifySchema] for the tables named by t. It returns an error wrapping
// [ErrInvalidOption] for a nil q or an unusable name.
func (t Tables) Verify(ctx context.Context, q Querier) error {
	if q == nil {
		return fmt.Errorf("webhook: verify: %w: nil querier", ErrInvalidOption)
	}
	t, err := t.resolve()
	if err != nil {
		return err
	}
	for _, s := range t.specs() {
		if err := sqlitedb.VerifyTable(ctx, q, s.name, s.columns); err != nil {
			return fmt.Errorf("webhook: verify: %w", err)
		}
		if err := checkStrict(ctx, q, s.name); err != nil {
			return fmt.Errorf("webhook: verify: %w", err)
		}
	}
	return nil
}

func checkStrict(ctx context.Context, q Querier, table string) error {
	var strict int
	err := q.QueryRowContext(ctx, "SELECT strict FROM pragma_table_list(?) WHERE schema = 'main'", table).Scan(&strict)
	if err != nil {
		return fmt.Errorf("table %q: read strict flag: %w", table, err)
	}
	if strict == 0 {
		return fmt.Errorf("%w: table %q is not STRICT", ErrSchemaMismatch, table)
	}
	return nil
}
