package changefeed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// ErrInvalid is returned (wrapped) for an invalid argument: a [Change]
// without type, id or action, a non-positive limit, or a table name that is
// not a plain SQL identifier.
var ErrInvalid = errors.New("changefeed: invalid argument")

// Errors returned (wrapped) by [Install] and [Verify]; test with errors.Is.
// They are the sqlitedb errors, so a check against either package works.
var (
	// ErrTableMissing means the changes table does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means the table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)

// Topic is the pubsub topic on which a [Recorder] publishes committed
// changes and on which [Handler] listens.
const Topic = "changefeed"

// Common values for [Change.Action]. Any non-empty string is accepted.
const (
	// Created marks a new resource.
	Created = "created"
	// Updated marks a modified resource.
	Updated = "updated"
	// Deleted marks a removed resource.
	Deleted = "deleted"
)

// DefaultTable is the name of the changes table that [Schema], [Install]
// and the package-level read functions use.
const DefaultTable Table = "changes"

// Schema is the SQL that creates the default table, [DefaultTable]. It is
// idempotent (CREATE TABLE IF NOT EXISTS) and safe to include in a migration;
// see [Verify] to check the result. The table is STRICT, the sequence column
// is AUTOINCREMENT, so numbers are never reused after pruning, and at is the
// time of the change in Unix milliseconds. For another table name use
// [SchemaFor].
const Schema = `CREATE TABLE IF NOT EXISTS changes (
    seq     INTEGER PRIMARY KEY AUTOINCREMENT,
    at      INTEGER NOT NULL,
    scope   TEXT    NOT NULL DEFAULT '',
    type    TEXT    NOT NULL,
    id      TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    version INTEGER NOT NULL DEFAULT 0
) STRICT`

// columns are the columns every changes table must have.
var columns = []sqlitedb.Column{ //nolint:gochecknoglobals // read-only table description
	{Name: "seq", Type: "INTEGER", PK: 1},
	{Name: "at", Type: "INTEGER", NotNull: true},
	{Name: "scope", Type: "TEXT", NotNull: true},
	{Name: "type", Type: "TEXT", NotNull: true},
	{Name: "id", Type: "TEXT", NotNull: true},
	{Name: "action", Type: "TEXT", NotNull: true},
	{Name: "version", Type: "INTEGER", NotNull: true},
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Table is the name of a changes table. The zero value is not valid; use
// [DefaultTable] or a plain SQL identifier ([A-Za-z_][A-Za-z0-9_]*). Its
// methods are the table-name aware forms of [Install], [Verify], [Since],
// [Oldest], [Latest] and [Prune], which use [DefaultTable].
type Table string

// check returns an error wrapping [ErrInvalid] when t is not an identifier.
func (t Table) check() error {
	if !identRE.MatchString(string(t)) {
		return fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalid, string(t))
	}
	return nil
}

// SchemaFor returns [Schema] for the table named name. It returns an error
// wrapping [ErrInvalid] when name is not a plain SQL identifier.
func SchemaFor(name string) (string, error) {
	t := Table(name)
	if err := t.check(); err != nil {
		return "", err
	}
	return "CREATE TABLE IF NOT EXISTS " + name + Schema[len("CREATE TABLE IF NOT EXISTS changes"):], nil
}

// Querier is the subset of *sql.DB, *sql.Tx and sqlitedb.Tx that the package
// uses. Every module declares its own identical copy, so a value from any of
// them satisfies it.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Tx is a [Querier] that can defer work until the transaction commits.
// sqlitedb.Tx satisfies it.
type Tx interface {
	Querier
	// AfterCommit registers fn to run only if the transaction commits.
	AfterCommit(fn func())
}

// Change is one entry of the feed. It carries identifiers only; clients
// re-read the resource, which applies authorization again.
type Change struct {
	// Seq is the position in the feed, assigned by [Recorder.Record]:
	// strictly increasing and never reused.
	Seq int64 `json:"seq"`
	// At is the time of the change in Unix milliseconds, set by Record.
	At int64 `json:"at"`
	// Scope groups changes, for example a tenant or space id. It may be
	// empty for global resources.
	Scope string `json:"scope,omitempty"`
	// Type is the resource type. Required.
	Type string `json:"type"`
	// ID is the resource id. Required.
	ID string `json:"id"`
	// Action is what happened ([Created], [Updated], [Deleted] or your own).
	// Required.
	Action string `json:"action"`
	// Version is the resource's version after the change, 0 if unversioned.
	Version int64 `json:"version,omitempty"`
}

// RecorderOption configures [NewRecorder].
type RecorderOption func(*Recorder)

// WithClock sets the source of [Change.At] for a [Recorder]. The default is
// time.Now. A nil function is ignored.
func WithClock(now func() time.Time) RecorderOption {
	return func(r *Recorder) {
		if now != nil {
			r.now = now
		}
	}
}

// WithTable sets the table a [Recorder] writes to. The default is
// [DefaultTable]. An invalid name makes Record return an error wrapping
// [ErrInvalid]. Give [Handler] the same name with [WithStreamTable].
func WithTable(name string) RecorderOption {
	return func(r *Recorder) { r.table = Table(name) }
}

// Recorder appends changes to the log. It is safe for concurrent use.
type Recorder struct {
	bus   *pubsub.Bus[Change]
	now   func() time.Time
	table Table
}

// NewRecorder returns a Recorder that wakes bus (topic [Topic]) after each
// committed change. A nil bus disables wake-ups: open streams then only
// catch up when a client reconnects.
func NewRecorder(bus *pubsub.Bus[Change], opts ...RecorderOption) *Recorder {
	r := &Recorder{bus: bus, now: time.Now, table: DefaultTable}
	for _, o := range opts {
		if o != nil {
			o(r)
		}
	}
	return r
}

// Record appends c through tx and returns its sequence number. Seq and At in
// c are ignored and assigned. When the transaction commits, the completed
// change is published on the bus; on rollback nothing is published. The
// recorder never begins, commits or rolls back tx.
//
// It returns an error wrapping [ErrInvalid] when Type, ID or Action is empty
// or the table name is invalid, and the database error (wrapped) when the insert fails.
func (r *Recorder) Record(ctx context.Context, tx Tx, c Change) (int64, error) {
	if c.Type == "" || c.ID == "" || c.Action == "" {
		return 0, fmt.Errorf("%w: change needs type, id and action", ErrInvalid)
	}
	if err := r.table.check(); err != nil {
		return 0, err
	}
	c.At = sqlitedb.Millis(r.now())
	res, err := tx.ExecContext(ctx,
		"INSERT INTO "+string(r.table)+" (at, scope, type, id, action, version) VALUES (?, ?, ?, ?, ?, ?)",
		c.At, c.Scope, c.Type, c.ID, c.Action, c.Version)
	if err != nil {
		return 0, fmt.Errorf("changefeed: record: %w", err)
	}
	c.Seq, err = res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("changefeed: record: %w", err)
	}
	if r.bus != nil {
		tx.AfterCommit(func() { r.bus.Publish(Topic, c) })
	}
	return c.Seq, nil
}

// Install creates the default changes table and verifies it. It is
// idempotent. When a table of that name already exists with other columns, or
// without STRICT (a database from before milliseconds), it returns an error
// wrapping [ErrSchemaMismatch] and changes nothing: see the migration in the
// README. With SQLite pass the writer pool. [Table.Install] takes another
// name.
func Install(ctx context.Context, q Querier) error { return DefaultTable.Install(ctx, q) }

// Install is [Install] for the table t. It returns an error wrapping
// [ErrInvalid] when t is not a plain identifier.
func (t Table) Install(ctx context.Context, q Querier) error {
	if err := t.check(); err != nil {
		return err
	}
	ddl, _ := SchemaFor(string(t))
	if err := sqlitedb.EnsureTable(ctx, q, string(t), ddl, columns); err != nil {
		return fmt.Errorf("changefeed: install: %w", err)
	}
	if err := t.checkStrict(ctx, q); err != nil {
		return fmt.Errorf("changefeed: install: %w", err)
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
		return fmt.Errorf("changefeed: verify: %w", err)
	}
	if err := t.checkStrict(ctx, q); err != nil {
		return fmt.Errorf("changefeed: verify: %w", err)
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

// Since returns up to limit changes with a sequence number greater than
// after, oldest first. It returns an error wrapping [ErrInvalid] when limit
// is not positive.
func Since(ctx context.Context, q Querier, after int64, limit int) ([]Change, error) {
	return DefaultTable.Since(ctx, q, after, limit)
}

// Since is [Since] for the table t.
func (t Table) Since(ctx context.Context, q Querier, after int64, limit int) ([]Change, error) {
	if err := t.check(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, fmt.Errorf("%w: limit must be positive", ErrInvalid)
	}
	rows, err := q.QueryContext(ctx,
		"SELECT seq, at, scope, type, id, action, version FROM "+string(t)+" WHERE seq > ? ORDER BY seq LIMIT ?",
		after, limit)
	if err != nil {
		return nil, fmt.Errorf("changefeed: since: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only; Err is checked below
	var out []Change
	for rows.Next() {
		var c Change
		if err := rows.Scan(&c.Seq, &c.At, &c.Scope, &c.Type, &c.ID, &c.Action, &c.Version); err != nil {
			return nil, fmt.Errorf("changefeed: since: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("changefeed: since: %w", err)
	}
	return out, nil
}

// Oldest returns the lowest retained sequence number, or 0 when the log is
// empty.
func Oldest(ctx context.Context, q Querier) (int64, error) {
	return DefaultTable.Oldest(ctx, q)
}

// Oldest is [Oldest] for the table t.
func (t Table) Oldest(ctx context.Context, q Querier) (int64, error) {
	return t.aggregate(ctx, q, "MIN")
}

// Latest returns the highest sequence number in the log, or 0 when it is
// empty.
func Latest(ctx context.Context, q Querier) (int64, error) {
	return DefaultTable.Latest(ctx, q)
}

// Latest is [Latest] for the table t.
func (t Table) Latest(ctx context.Context, q Querier) (int64, error) {
	return t.aggregate(ctx, q, "MAX")
}

func (t Table) aggregate(ctx context.Context, q Querier, fn string) (int64, error) {
	if err := t.check(); err != nil {
		return 0, err
	}
	var n sql.NullInt64
	if err := q.QueryRowContext(ctx, "SELECT "+fn+"(seq) FROM "+string(t)).Scan(&n); err != nil {
		return 0, fmt.Errorf("changefeed: %s: %w", fn, err)
	}
	return n.Int64, nil
}

// Prune deletes changes with a sequence number below before and returns how
// many it deleted. Clients positioned before the remaining log get a gap
// event from [Handler] the next time they connect or are woken. Pruning
// inside a retention window is the caller's policy, for example "everything
// older than a week", looked up with [Since] or a query of your own.
func Prune(ctx context.Context, q Querier, before int64) (int64, error) {
	return DefaultTable.Prune(ctx, q, before)
}

// Prune is [Prune] for the table t.
func (t Table) Prune(ctx context.Context, q Querier, before int64) (int64, error) {
	if err := t.check(); err != nil {
		return 0, err
	}
	res, err := q.ExecContext(ctx, "DELETE FROM "+string(t)+" WHERE seq < ?", before)
	if err != nil {
		return 0, fmt.Errorf("changefeed: prune: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("changefeed: prune: %w", err)
	}
	return n, nil
}
