package outbox

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned (wrapped) by [Install] and [Verify]; test with errors.Is.
// They are the sqlitedb errors, so a check against either package works.
var (
	// ErrTableMissing means the outbox table does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means the table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)

// DefaultTable is the name of the outbox table that [Schema], [Install],
// [Enqueue] and [NewRelay] use unless told otherwise.
const DefaultTable Table = "event_outbox"

// Schema creates the default outbox table, [DefaultTable], and its indexes. It
// is idempotent (CREATE ... IF NOT EXISTS) and written in the SQLite dialect:
// run it once at start-up, put it in a migration, or use [Install], which also
// checks the result (see [Verify]). The table is STRICT and every time is
// Unix milliseconds in UTC. For another table name use [SchemaFor].
//
// A row is pending until it is published (published_at set) or
// dead-lettered (dead_at set). Each query of [Relay] and [Relay.Status] has a
// partial index of its own, so none scans the table of settled rows. Columns
// other than these two are managed by [Enqueue] and [Relay]; do not update
// them by hand. Index names are the table name plus a suffix.
//
// next_attempt_at has no meaning for a dead row, so 0 there marks one given up
// with [Relay.GiveUp]; [Relay.Requeue] sets the time again.
const Schema = `CREATE TABLE IF NOT EXISTS event_outbox (
    id              TEXT    PRIMARY KEY,
    subject         TEXT    NOT NULL,
    type            TEXT    NOT NULL DEFAULT '',
    headers         TEXT    NOT NULL DEFAULT '{}',
    payload         BLOB    NOT NULL,
    created_at      INTEGER NOT NULL,
    next_attempt_at INTEGER NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0,
    last_error      TEXT    NOT NULL DEFAULT '',
    published_at    INTEGER,
    dead_at         INTEGER
) STRICT;
CREATE INDEX IF NOT EXISTS event_outbox_pending ON event_outbox (created_at)
    WHERE published_at IS NULL AND dead_at IS NULL;
CREATE INDEX IF NOT EXISTS event_outbox_failing ON event_outbox (created_at)
    WHERE published_at IS NULL AND last_error <> '';
CREATE INDEX IF NOT EXISTS event_outbox_published ON event_outbox (published_at)
    WHERE published_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS event_outbox_dead ON event_outbox (dead_at)
    WHERE dead_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS event_outbox_settled ON event_outbox (COALESCE(published_at, dead_at))
    WHERE published_at IS NOT NULL OR dead_at IS NOT NULL;`

// columns are the columns every outbox table must have.
var columns = []sqlitedb.Column{ //nolint:gochecknoglobals // read-only table description
	{Name: "id", Type: "TEXT", PK: 1},
	{Name: "subject", Type: "TEXT", NotNull: true},
	{Name: "type", Type: "TEXT", NotNull: true},
	{Name: "headers", Type: "TEXT", NotNull: true},
	{Name: "payload", Type: "BLOB", NotNull: true},
	{Name: "created_at", Type: "INTEGER", NotNull: true},
	{Name: "next_attempt_at", Type: "INTEGER", NotNull: true},
	{Name: "attempts", Type: "INTEGER", NotNull: true},
	{Name: "last_error", Type: "TEXT", NotNull: true},
	{Name: "published_at", Type: "INTEGER"},
	{Name: "dead_at", Type: "INTEGER"},
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Table is the name of an outbox table. The zero value is not valid; use
// [DefaultTable] or a plain SQL identifier ([A-Za-z_][A-Za-z0-9_]*). Its
// methods are the table-name aware forms of [Install] and [Verify]; pass
// the same name to [Enqueue] and [NewRelay] with [WithTable] and
// [WithRelayTable].
type Table string

// check returns an error wrapping [ErrInvalid] when t is not an identifier.
func (t Table) check() error {
	if !identRE.MatchString(string(t)) {
		return fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalid, string(t))
	}
	return nil
}

// sql replaces {t} in a query template with the table name.
func (t Table) sql(q string) string { return strings.ReplaceAll(q, "{t}", string(t)) }

// SchemaFor returns [Schema] for the table named name: the table and its
// indexes, which are named name plus a suffix. It returns an error wrapping
// [ErrInvalid] when name is not a plain SQL identifier.
func SchemaFor(name string) (string, error) {
	if err := Table(name).check(); err != nil {
		return "", err
	}
	return strings.ReplaceAll(Schema, string(DefaultTable), name), nil
}

// Install creates the default outbox table and its indexes and verifies
// the table. It is idempotent. When a table of that name already exists
// with other columns, or without STRICT (a database from before
// milliseconds), it returns an error wrapping [ErrSchemaMismatch] and changes
// nothing: see the migration in the README. With SQLite pass the writer
// pool. [Table.Install] takes another name.
func Install(ctx context.Context, q Querier) error { return DefaultTable.Install(ctx, q) }

// Install is [Install] for the table t. It returns an error wrapping
// [ErrInvalid] when t is not a plain identifier.
func (t Table) Install(ctx context.Context, q Querier) error {
	if err := t.check(); err != nil {
		return err
	}
	ddl, _ := SchemaFor(string(t))
	if err := sqlitedb.EnsureTable(ctx, q, string(t), ddl, columns); err != nil {
		return fmt.Errorf("outbox: install: %w", err)
	}
	if err := t.checkStrict(ctx, q); err != nil {
		return fmt.Errorf("outbox: install: %w", err)
	}
	return nil
}

// Verify checks that the default table exists with the columns of [Schema]
// and is STRICT. Apps that copy [Schema] into their own migrations call it
// afterwards. It returns an error wrapping [ErrTableMissing] or
// [ErrSchemaMismatch], or a database error. [Table.Verify] takes another
// name.
func Verify(ctx context.Context, q Querier) error { return DefaultTable.Verify(ctx, q) }

// Verify is [Verify] for the table t. It returns an error wrapping
// [ErrInvalid] when t is not a plain identifier.
func (t Table) Verify(ctx context.Context, q Querier) error {
	if err := t.check(); err != nil {
		return err
	}
	if err := sqlitedb.VerifyTable(ctx, q, string(t), columns); err != nil {
		return fmt.Errorf("outbox: verify: %w", err)
	}
	if err := t.checkStrict(ctx, q); err != nil {
		return fmt.Errorf("outbox: verify: %w", err)
	}
	return nil
}

// checkStrict fails with [ErrSchemaMismatch] when the table is not STRICT.
// The columns of a pre-milliseconds table are identical to the current ones,
// so this is what makes Install refuse it.
func (t Table) checkStrict(ctx context.Context, q Querier) error {
	var strict int
	err := q.QueryRowContext(ctx, "SELECT strict FROM pragma_table_list(?) WHERE schema = 'main'", string(t)).Scan(&strict)
	if err != nil {
		return fmt.Errorf("table %q: read strict flag: %w", string(t), err)
	}
	if strict == 0 {
		return fmt.Errorf("%w: table %q is not STRICT", ErrSchemaMismatch, string(t))
	}
	return nil
}
