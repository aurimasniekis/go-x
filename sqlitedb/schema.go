package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Errors returned by [VerifyTable] and [EnsureTable]. Both are wrapped with a
// message that names the table and every difference; test with errors.Is.
var (
	// ErrTableMissing means the table does not exist.
	ErrTableMissing = errors.New("sqlitedb: table does not exist")
	// ErrSchemaMismatch means the table exists but its columns differ from
	// the expected ones: a column is missing, unexpected, or has another
	// type, NOT NULL flag or primary-key position.
	ErrSchemaMismatch = errors.New("sqlitedb: table columns do not match")
)

// Column describes one expected column of a table, as PRAGMA table_info
// reports it. Defaults, CHECK constraints, indexes and the STRICT flag are
// not compared.
type Column struct {
	// Name is the column name, compared exactly.
	Name string
	// Type is the declared type ("INTEGER", "TEXT", "BLOB", "REAL", ...),
	// compared case-insensitively.
	Type string
	// NotNull is true for a NOT NULL column. It is not compared for primary
	// key columns: SQLite reports them NOT NULL in STRICT tables (and
	// WITHOUT ROWID tables) but not in ordinary ones.
	NotNull bool
	// PK is the 1-based position of the column in the primary key, 0 when
	// it is not part of it.
	PK int
}

// Querier is the part of *sql.DB, *sql.Conn, *sql.Tx and [*Tx] that
// [VerifyTable] needs.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Execer is a [Querier] that can also run the DDL given to [EnsureTable]:
// *sql.DB, *sql.Conn, *sql.Tx and [*Tx] all qualify.
type Execer interface {
	Querier
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// VerifyTable checks that table has exactly the columns in want, in any
// order. It returns nil when they match, an error wrapping [ErrTableMissing]
// when the table does not exist, and an error wrapping [ErrSchemaMismatch]
// listing every difference otherwise. Other errors come from the database.
//
// Store modules call it from Install (through [EnsureTable]) and from their
// Verify function, so an app that copies a module's SQL into its own
// migrations can check the result:
//
//	err := sqlitedb.VerifyTable(ctx, db.Read(), "jobs", []sqlitedb.Column{
//		{Name: "id", Type: "TEXT", PK: 1},
//		{Name: "state", Type: "TEXT", NotNull: true},
//	})
func VerifyTable(ctx context.Context, q Querier, table string, want []Column) error {
	rows, err := q.QueryContext(ctx,
		`SELECT name, type, "notnull", pk FROM pragma_table_info(?)`, table)
	if err != nil {
		return fmt.Errorf("sqlitedb: table %q: read columns: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	have := make(map[string]Column)
	for rows.Next() {
		var c Column
		var notNull int
		if err := rows.Scan(&c.Name, &c.Type, &notNull, &c.PK); err != nil {
			return fmt.Errorf("sqlitedb: table %q: read columns: %w", table, err)
		}
		c.NotNull = notNull != 0
		have[c.Name] = c
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("sqlitedb: table %q: read columns: %w", table, err)
	}
	if len(have) == 0 {
		return fmt.Errorf("%w: %q", ErrTableMissing, table)
	}
	var problems []string
	wanted := make(map[string]bool, len(want))
	for _, w := range want {
		wanted[w.Name] = true
		h, ok := have[w.Name]
		if !ok {
			problems = append(problems, fmt.Sprintf("missing column %s (%s)", w.Name, describe(w)))
			continue
		}
		if w.PK > 0 {
			h.NotNull, w.NotNull = true, true
		}
		if !strings.EqualFold(h.Type, w.Type) || h.NotNull != w.NotNull || h.PK != w.PK {
			problems = append(problems, fmt.Sprintf("column %s is %s, want %s", w.Name, describe(h), describe(w)))
		}
	}
	for name := range have {
		if !wanted[name] {
			problems = append(problems, "unexpected column "+name)
		}
	}
	if len(problems) == 0 {
		return nil
	}
	slices.Sort(problems)
	return fmt.Errorf("%w: table %q: %s", ErrSchemaMismatch, table, strings.Join(problems, "; "))
}

// EnsureTable creates a table and checks that it ends up as expected. It runs
// ddl and then verifies table against want, so a table that already exists
// under the same name with other columns fails with an error wrapping
// [ErrSchemaMismatch] instead of being silently kept, as a bare CREATE
// TABLE IF NOT EXISTS would.
//
// ddl is a script of idempotent statements (CREATE TABLE IF NOT EXISTS,
// CREATE INDEX IF NOT EXISTS) that may create indexes too. A table that
// exists with different columns is detected before ddl runs, so the script
// never touches it. Call EnsureTable from a [DB.Tx] to make the whole install
// atomic. It returns errors from the database and the errors of [VerifyTable]
// (ErrTableMissing means ddl did not create the table).
func EnsureTable(ctx context.Context, x Execer, table, ddl string, want []Column) error {
	if err := VerifyTable(ctx, x, table, want); err != nil && !errors.Is(err, ErrTableMissing) {
		return err
	}
	if _, err := x.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("sqlitedb: table %q: create: %w", table, err)
	}
	return VerifyTable(ctx, x, table, want)
}

func describe(c Column) string {
	s := strings.ToUpper(c.Type)
	if c.NotNull {
		s += " NOT NULL"
	}
	if c.PK > 0 {
		s += fmt.Sprintf(" PRIMARY KEY(%d)", c.PK)
	}
	return s
}
