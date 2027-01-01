package approval

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Default table names.
const (
	// DefaultRequestsTable is the default table of requests.
	DefaultRequestsTable = "approvals"
	// DefaultDecisionsTable is the default table of votes.
	DefaultDecisionsTable = "approval_decisions"
)

const schemaRequests = `CREATE TABLE IF NOT EXISTS approvals (
    id          TEXT    NOT NULL PRIMARY KEY,
    tenant      TEXT    NOT NULL,
    requester   TEXT    NOT NULL,
    digest      TEXT    NOT NULL,
    join_key    TEXT    NOT NULL,
    operation   TEXT    NOT NULL,
    requirement TEXT    NOT NULL,
    uses        INTEGER NOT NULL,
    uses_left   INTEGER NOT NULL CHECK (uses_left >= 0),
    scope       TEXT    NOT NULL,
    state       TEXT    NOT NULL CHECK (state IN ('pending','approved','rejected','canceled','revoked','used','invalidated')),
    step        INTEGER NOT NULL,
    version     INTEGER NOT NULL,
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    approved_at INTEGER NOT NULL,
    closed_at   INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS approvals_join ON approvals (join_key, expires_at);
CREATE INDEX IF NOT EXISTS approvals_requester ON approvals (tenant, requester, state, expires_at);
CREATE INDEX IF NOT EXISTS approvals_created ON approvals (tenant, created_at, id);
`

const schemaDecisions = `CREATE TABLE IF NOT EXISTS approval_decisions (
    request_id TEXT    NOT NULL REFERENCES approvals (id) ON DELETE CASCADE,
    step       INTEGER NOT NULL,
    approvers  TEXT    NOT NULL,
    actor      TEXT    NOT NULL,
    approve    INTEGER NOT NULL CHECK (approve IN (0,1)),
    comment    TEXT    NOT NULL,
    at         INTEGER NOT NULL,
    PRIMARY KEY (request_id, step, approvers, actor, approve)
) STRICT;
`

// Schema creates the two default tables and their indexes, in the SQLite
// dialect. It is idempotent: put it in a migration, or use [Install], which
// also checks the result. The tables are STRICT. Times are Unix milliseconds,
// 0 meaning not set. operation is the canonical JSON of the operation and
// requirement the requirement as JSON, its durations in milliseconds. For other names use [SchemaFor].
const Schema = schemaRequests + schemaDecisions

// Tables names the tables. An empty field means the default. Index names are
// the table name plus a suffix.
type Tables struct {
	Requests, Decisions string
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (t Tables) resolve() (Tables, error) {
	if t.Requests == "" {
		t.Requests = DefaultRequestsTable
	}
	if t.Decisions == "" {
		t.Decisions = DefaultDecisionsTable
	}
	for _, n := range []string{t.Requests, t.Decisions} {
		if !identRE.MatchString(n) {
			return t, fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalidOption, n)
		}
	}
	if strings.EqualFold(t.Requests, t.Decisions) {
		return t, fmt.Errorf("%w: both tables are named %q", ErrInvalidOption, t.Requests)
	}
	return t, nil
}

// rename replaces the default table names. "approval_decisions" does not
// contain "approvals", so the replacements cannot overlap.
func (t Tables) rename(query string) string {
	return strings.NewReplacer(DefaultRequestsTable, t.Requests, DefaultDecisionsTable, t.Decisions).Replace(query)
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
	key := func(c sqlitedb.Column, pk int) sqlitedb.Column {
		c.PK = pk
		return c
	}
	return []tableSpec{
		{t.Requests, t.rename(schemaRequests), []sqlitedb.Column{
			key(text("id"), 1), text("tenant"), text("requester"), text("digest"), text("join_key"),
			text("operation"), text("requirement"), num("uses"), num("uses_left"),
			text("scope"), text("state"), num("step"), num("version"), num("created_at"), num("expires_at"),
			num("approved_at"), num("closed_at"),
		}},
		{t.Decisions, t.rename(schemaDecisions), []sqlitedb.Column{
			key(text("request_id"), 1), key(num("step"), 2), key(text("approvers"), 3), key(text("actor"), 4), key(num("approve"), 5), text("comment"), num("at"),
		}},
	}
}

// Install creates the tables and indexes and verifies the tables, in one
// transaction. It is safe to call on every start. A table of the same name with
// other columns, or one that is not STRICT, returns an error wrapping
// [ErrSchemaMismatch] and nothing is changed. A nil db or an unusable name
// returns an error wrapping [ErrInvalidOption]. [WithTables] sets other names.
func Install(ctx context.Context, db *sqlitedb.DB, opts ...StoreOption) error {
	return eachTable(ctx, db, "install", opts, sqlitedb.EnsureTable)
}

// Verify checks that the tables exist with the columns of [Schema] and are
// STRICT, for applications that copy the SQL into their own migrations. It
// returns an error wrapping [ErrTableMissing], [ErrSchemaMismatch] or
// [ErrInvalidOption].
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...StoreOption) error {
	return eachTable(ctx, db, "verify", opts,
		func(ctx context.Context, x sqlitedb.Execer, table, _ string, want []sqlitedb.Column) error {
			return sqlitedb.VerifyTable(ctx, x, table, want)
		})
}

func eachTable(ctx context.Context, db *sqlitedb.DB, what string, opts []StoreOption,
	fn func(context.Context, sqlitedb.Execer, string, string, []sqlitedb.Column) error,
) error {
	s, err := NewSQLiteStore(db, opts...)
	if err != nil {
		return err
	}
	err = db.Tx(ctx, "approval."+what, func(tx *sqlitedb.Tx) error {
		for _, t := range s.tables.specs() {
			if err := fn(ctx, tx, t.name, t.ddl, t.columns); err != nil {
				return err
			}
			var strict bool
			err := tx.QueryRowContext(ctx, "SELECT strict FROM pragma_table_list(?) WHERE schema = 'main'", t.name).Scan(&strict)
			if err != nil {
				return fmt.Errorf("table %q: read strict flag: %w", t.name, err)
			}
			if !strict {
				return fmt.Errorf("%w: table %q is not STRICT", ErrSchemaMismatch, t.name)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("approval: %s: %w", what, err)
	}
	return nil
}
