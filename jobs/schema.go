package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned (wrapped) by [Install] and [Verify]; test with errors.Is.
// They are the sqlitedb errors, so a check against either package works.
var (
	// ErrTableMissing means the jobs table does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means the table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)

// DefaultTable is the name of the jobs table that [Schema], [Install] and
// [NewRunner] use unless [WithTable] says otherwise.
const DefaultTable Table = "jobs"

// Schema is the SQL that creates the default jobs table, [DefaultTable], and
// its indexes. It is idempotent (every statement is IF NOT EXISTS) and holds
// several statements separated by semicolons: run it with [Install], or put
// it in a migration and check the result with [Verify]. For another table
// name use [SchemaFor].
//
// The table is STRICT. Columns: id (text primary key), kind, payload (blob),
// state (queued, running, succeeded or failed; a CHECK enforces it),
// attempts and max_attempts, run_at (when the job is next due),
// lease_expires_at (set while running), dedup_key, correlation_id,
// last_error, and created_at and updated_at. Every time is an INTEGER of
// Unix milliseconds. Ids are "job_" followed by a lowercase ULID unless the
// caller sets another with [WithIDFunc].
const Schema = `CREATE TABLE IF NOT EXISTS jobs (
    id               TEXT    NOT NULL PRIMARY KEY,
    kind             TEXT    NOT NULL,
    payload          BLOB    NOT NULL,
    state            TEXT    NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed')),
    attempts         INTEGER NOT NULL DEFAULT 0,
    max_attempts     INTEGER NOT NULL,
    run_at           INTEGER NOT NULL,
    lease_expires_at INTEGER,
    dedup_key        TEXT,
    correlation_id   TEXT    NOT NULL DEFAULT '',
    last_error       TEXT    NOT NULL DEFAULT '',
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS jobs_due ON jobs (state, run_at);
CREATE UNIQUE INDEX IF NOT EXISTS jobs_dedup ON jobs (kind, dedup_key)
    WHERE dedup_key IS NOT NULL AND state IN ('queued', 'running');
`

// columns are the columns every jobs table must have.
var columns = []sqlitedb.Column{ //nolint:gochecknoglobals // read-only table description
	{Name: "id", Type: "TEXT", NotNull: true, PK: 1},
	{Name: "kind", Type: "TEXT", NotNull: true},
	{Name: "payload", Type: "BLOB", NotNull: true},
	{Name: "state", Type: "TEXT", NotNull: true},
	{Name: "attempts", Type: "INTEGER", NotNull: true},
	{Name: "max_attempts", Type: "INTEGER", NotNull: true},
	{Name: "run_at", Type: "INTEGER", NotNull: true},
	{Name: "lease_expires_at", Type: "INTEGER"},
	{Name: "dedup_key", Type: "TEXT"},
	{Name: "correlation_id", Type: "TEXT", NotNull: true},
	{Name: "last_error", Type: "TEXT", NotNull: true},
	{Name: "created_at", Type: "INTEGER", NotNull: true},
	{Name: "updated_at", Type: "INTEGER", NotNull: true},
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Table is the name of a jobs table. The zero value is not valid; use
// [DefaultTable] or a plain SQL identifier ([A-Za-z_][A-Za-z0-9_]*). Its
// methods are the table-name aware forms of [Install] and [Verify]. Give the
// same name to [WithTable].
type Table string

// check returns an error wrapping [ErrInvalidOption] when t is not an
// identifier.
func (t Table) check() error {
	if !identRE.MatchString(string(t)) {
		return fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalidOption, string(t))
	}
	return nil
}

// SchemaFor returns [Schema] for the table named name; its indexes are named
// name_due and name_dedup. It returns an error wrapping [ErrInvalidOption]
// when name is not a plain SQL identifier.
func SchemaFor(name string) (string, error) {
	if err := Table(name).check(); err != nil {
		return "", err
	}
	return strings.ReplaceAll(Schema, "jobs", name), nil
}

// Executor is the subset of *sql.DB, *sql.Conn, *sql.Tx and the sqlitedb
// types that [Install] and [Verify] need.
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Install creates the default jobs table and its indexes and verifies them.
// It is safe to call on every start. When a table of that name already
// exists with other columns, or without STRICT (a database from before
// milliseconds), it returns an error wrapping [ErrSchemaMismatch] and changes
// nothing: see the migration in the README. With SQLite pass the writer
// pool. It returns an error wrapping [ErrInvalidOption] for a nil db.
// [Table.Install] takes another name.
func Install(ctx context.Context, db Executor) error { return DefaultTable.Install(ctx, db) }

// Install is [Install] for the table t. It returns an error wrapping
// [ErrInvalidOption] when t is not a plain identifier.
func (t Table) Install(ctx context.Context, db Executor) error {
	if db == nil {
		return fmt.Errorf("jobs: install: %w: nil database", ErrInvalidOption)
	}
	ddl, err := SchemaFor(string(t))
	if err != nil {
		return err
	}
	if err := sqlitedb.EnsureTable(ctx, db, string(t), ddl, columns); err != nil {
		return fmt.Errorf("jobs: install: %w", err)
	}
	if err := t.checkStrict(ctx, db); err != nil {
		return fmt.Errorf("jobs: install: %w", err)
	}
	return nil
}

// Verify checks that the default table exists with the columns of [Schema]
// and is STRICT. Apps that copy [Schema] into their own migrations call it
// afterwards. It returns an error wrapping [ErrTableMissing] or
// [ErrSchemaMismatch], or a database error. [Table.Verify] takes another
// name.
func Verify(ctx context.Context, db Executor) error { return DefaultTable.Verify(ctx, db) }

// Verify is [Verify] for the table t. It returns an error wrapping
// [ErrInvalidOption] when t is not a plain identifier.
func (t Table) Verify(ctx context.Context, db Executor) error {
	if db == nil {
		return fmt.Errorf("jobs: verify: %w: nil database", ErrInvalidOption)
	}
	if err := t.check(); err != nil {
		return err
	}
	if err := sqlitedb.VerifyTable(ctx, db, string(t), columns); err != nil {
		return fmt.Errorf("jobs: verify: %w", err)
	}
	if err := t.checkStrict(ctx, db); err != nil {
		return fmt.Errorf("jobs: verify: %w", err)
	}
	return nil
}

// checkStrict fails with [ErrSchemaMismatch] when the table is not STRICT.
func (t Table) checkStrict(ctx context.Context, db Executor) error {
	var strict int
	err := db.QueryRowContext(ctx, "SELECT strict FROM pragma_table_list(?) WHERE schema = 'main'", string(t)).Scan(&strict)
	if err != nil {
		return fmt.Errorf("table %q: read strict flag: %w", string(t), err)
	}
	if strict == 0 {
		return fmt.Errorf("%w: table %q is not STRICT", ErrSchemaMismatch, string(t))
	}
	return nil
}
