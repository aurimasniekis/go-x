package auditchain

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned (wrapped) by [Install], [Tables.Install] and [Verify]; test
// with errors.Is. They are the sqlitedb errors, so a check against either
// package works.
var (
	// ErrTableMissing means one of the tables does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means a table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)

// Default table names.
const (
	// DefaultEventsTable is the name of the events table.
	DefaultEventsTable = "audit_events"
	// DefaultPruneTable is the name of the table that holds the prune anchor.
	DefaultPruneTable = "audit_prune"
)

// Schema is the SQL that creates the default tables ([DefaultEventsTable],
// [DefaultPruneTable]) and their indexes. Every statement is idempotent
// (IF NOT EXISTS), so it is safe to include in a migration; call [Verify]
// afterwards to check the result. The tables are STRICT and every time
// (at, through_at) is in Unix milliseconds. For other table names use
// [SchemaFor].
const Schema = `CREATE TABLE IF NOT EXISTS audit_events (
	seq INTEGER PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	at INTEGER NOT NULL,
	action TEXT NOT NULL,
	outcome TEXT NOT NULL,
	reason TEXT NOT NULL,
	actor_kind TEXT NOT NULL,
	actor_id TEXT NOT NULL,
	actor_name TEXT NOT NULL,
	actor_via TEXT NOT NULL,
	actor_run TEXT NOT NULL,
	actor_channel TEXT NOT NULL,
	target_kind TEXT NOT NULL,
	target_id TEXT NOT NULL,
	target_name TEXT NOT NULL,
	request_id TEXT NOT NULL,
	correlation_id TEXT NOT NULL,
	ip TEXT NOT NULL,
	user_agent TEXT NOT NULL,
	via TEXT NOT NULL,
	details TEXT NOT NULL,
	sealed BLOB NOT NULL,
	prev_hash BLOB NOT NULL,
	hash BLOB NOT NULL
) STRICT;
CREATE TABLE IF NOT EXISTS audit_prune (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	through_seq INTEGER NOT NULL,
	through_hash BLOB NOT NULL,
	through_at INTEGER NOT NULL,
	pruned INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS audit_events_at ON audit_events (at);
CREATE INDEX IF NOT EXISTS audit_events_action ON audit_events (action, seq);
CREATE INDEX IF NOT EXISTS audit_events_actor ON audit_events (actor_id, seq);
CREATE INDEX IF NOT EXISTS audit_events_target ON audit_events (target_kind, target_id, seq);`

// Tables names the two tables of a chain.
type Tables struct {
	// Events is the events table.
	Events string
	// Prune is the prune anchor table.
	Prune string
}

// DefaultTables returns [Tables] with the default names.
func DefaultTables() Tables { return Tables{Events: DefaultEventsTable, Prune: DefaultPruneTable} }

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// check returns an error wrapping [ErrInvalidOption] when a name is not a
// plain SQL identifier or both names are equal.
func (t Tables) check() error {
	for _, n := range []string{t.Events, t.Prune} {
		if !identRE.MatchString(n) {
			return fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalidOption, n)
		}
	}
	if strings.EqualFold(t.Events, t.Prune) {
		return fmt.Errorf("%w: events and prune tables are both named %q", ErrInvalidOption, t.Events)
	}
	return nil
}

// SchemaFor returns [Schema] for the tables in t; the index names start with
// the events table's name. It returns an error wrapping [ErrInvalidOption]
// when a name is not a plain SQL identifier ([A-Za-z_][A-Za-z0-9_]*) or both
// names are equal.
func SchemaFor(t Tables) (string, error) {
	if err := t.check(); err != nil {
		return "", err
	}
	s := strings.ReplaceAll(Schema, "audit_events", t.Events)
	return strings.ReplaceAll(s, "audit_prune", t.Prune), nil
}

// eventColumns and pruneColumns are the columns the tables must have.
var eventColumns = []sqlitedb.Column{ //nolint:gochecknoglobals // read-only table description
	{Name: "seq", Type: "INTEGER", PK: 1},
	{Name: "id", Type: "TEXT", NotNull: true},
	{Name: "at", Type: "INTEGER", NotNull: true},
	{Name: "action", Type: "TEXT", NotNull: true},
	{Name: "outcome", Type: "TEXT", NotNull: true},
	{Name: "reason", Type: "TEXT", NotNull: true},
	{Name: "actor_kind", Type: "TEXT", NotNull: true},
	{Name: "actor_id", Type: "TEXT", NotNull: true},
	{Name: "actor_name", Type: "TEXT", NotNull: true},
	{Name: "actor_via", Type: "TEXT", NotNull: true},
	{Name: "actor_run", Type: "TEXT", NotNull: true},
	{Name: "actor_channel", Type: "TEXT", NotNull: true},
	{Name: "target_kind", Type: "TEXT", NotNull: true},
	{Name: "target_id", Type: "TEXT", NotNull: true},
	{Name: "target_name", Type: "TEXT", NotNull: true},
	{Name: "request_id", Type: "TEXT", NotNull: true},
	{Name: "correlation_id", Type: "TEXT", NotNull: true},
	{Name: "ip", Type: "TEXT", NotNull: true},
	{Name: "user_agent", Type: "TEXT", NotNull: true},
	{Name: "via", Type: "TEXT", NotNull: true},
	{Name: "details", Type: "TEXT", NotNull: true},
	{Name: "sealed", Type: "BLOB", NotNull: true},
	{Name: "prev_hash", Type: "BLOB", NotNull: true},
	{Name: "hash", Type: "BLOB", NotNull: true},
}

var pruneColumns = []sqlitedb.Column{ //nolint:gochecknoglobals // read-only table description
	{Name: "id", Type: "INTEGER", PK: 1},
	{Name: "through_seq", Type: "INTEGER", NotNull: true},
	{Name: "through_hash", Type: "BLOB", NotNull: true},
	{Name: "through_at", Type: "INTEGER", NotNull: true},
	{Name: "pruned", Type: "INTEGER", NotNull: true},
}

// Install creates the default tables and verifies them. See [Tables.Install].
func Install(ctx context.Context, q audit.Querier) error { return DefaultTables().Install(ctx, q) }

// Install creates the tables and their indexes when they do not exist and
// verifies them. It is idempotent. When a table of that name already exists
// with other columns, or without STRICT (a database from before milliseconds
// and STRICT), it returns an error wrapping [ErrSchemaMismatch] and changes
// nothing: see the migration in the README. With SQLite pass the writer pool
// ([sqlitedb.DB.Write]), or a transaction to make the install atomic. It
// returns an error wrapping [ErrInvalidOption] for invalid names.
func (t Tables) Install(ctx context.Context, q audit.Querier) error {
	ddl, err := SchemaFor(t)
	if err != nil {
		return err
	}
	for _, e := range []struct {
		name string
		cols []sqlitedb.Column
	}{{t.Events, eventColumns}, {t.Prune, pruneColumns}} {
		// An existing table with other columns must fail before the script
		// touches anything; a missing one is created by the script below.
		if err := t.verifyOne(ctx, q, e.name, e.cols); err != nil && !errors.Is(err, ErrTableMissing) {
			return fmt.Errorf("auditchain: install: %w", err)
		}
	}
	if _, err := q.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("auditchain: install: create schema: %w", err)
	}
	if err := t.Verify(ctx, q); err != nil {
		return fmt.Errorf("auditchain: install: %w", err)
	}
	return nil
}

// Verify checks that the default tables exist with the columns of [Schema]
// and are STRICT. Apps that copy [Schema] into their own migrations call it
// afterwards. See [Tables.Verify]. (To check the hash chain, use
// [Store.Verify].)
func Verify(ctx context.Context, q audit.Querier) error { return DefaultTables().Verify(ctx, q) }

// Verify checks that both tables exist with the expected columns and are
// STRICT. It returns an error wrapping [ErrTableMissing] or
// [ErrSchemaMismatch], one wrapping [ErrInvalidOption] for invalid names, or
// a database error.
func (t Tables) Verify(ctx context.Context, q audit.Querier) error {
	if err := t.check(); err != nil {
		return err
	}
	for _, e := range []struct {
		name string
		cols []sqlitedb.Column
	}{{t.Events, eventColumns}, {t.Prune, pruneColumns}} {
		if err := t.verifyOne(ctx, q, e.name, e.cols); err != nil {
			return fmt.Errorf("auditchain: verify: %w", err)
		}
	}
	return nil
}

// verifyOne checks one table's columns and its STRICT flag. Tables created
// before STRICT have the same columns, so the flag is what makes Install
// refuse them.
func (Tables) verifyOne(ctx context.Context, q audit.Querier, name string, cols []sqlitedb.Column) error {
	if err := sqlitedb.VerifyTable(ctx, q, name, cols); err != nil {
		return err
	}
	var strict int
	err := q.QueryRowContext(ctx, "SELECT strict FROM pragma_table_list(?) WHERE schema = 'main'", name).Scan(&strict)
	if err != nil {
		return fmt.Errorf("table %q: read strict flag: %w", name, err)
	}
	if strict == 0 {
		return fmt.Errorf("%w: table %q is not STRICT", ErrSchemaMismatch, name)
	}
	return nil
}
