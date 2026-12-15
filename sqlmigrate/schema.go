package sqlmigrate

import (
	"context"
	"fmt"
	"strings"
)

// Schema is the SQL that creates the migrations table under its default name
// (DefaultTable): a SQLite STRICT table with INTEGER columns and applied_at
// in Unix milliseconds, UTC. It is what Install runs, and what an app can
// copy into its own bootstrap SQL (then check it with Verify). SchemaFor
// returns it for another table name, and Migrator.Schema for a Migrator's
// options.
const Schema = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    applied_at INTEGER NOT NULL
) STRICT`

// SchemaFor returns Schema for the table called table (the same identifier
// rules as WithTable). It returns an error wrapping ErrInvalid for a bad name.
func SchemaFor(table string) (string, error) {
	if !validTable(table) {
		return "", fmt.Errorf("%w: table name %q", ErrInvalid, table)
	}
	return schemaSQL(table, true), nil
}

// schemaSQL builds the CREATE TABLE statement: SQLite STRICT with INTEGER
// columns, or portable with BIGINT columns and no STRICT.
func schemaSQL(table string, strict bool) string {
	typ, tail := "INTEGER", " STRICT"
	if !strict {
		typ, tail = "BIGINT", ""
	}
	return "CREATE TABLE IF NOT EXISTS " + table + " (\n" +
		"    version " + typ + " NOT NULL PRIMARY KEY,\n" +
		"    name TEXT NOT NULL,\n" +
		"    checksum TEXT NOT NULL,\n" +
		"    applied_at " + typ + " NOT NULL\n" +
		")" + tail
}

// Schema returns the CREATE TABLE statement Install runs for m: Schema with
// the WithTable name, and with BIGINT columns and no STRICT after
// WithStrict(false).
func (m *Migrator) Schema() string { return m.createSQL }

// Install creates the migrations table when it is missing, then checks it
// with Verify. A table of the same name with other columns is not touched:
// Install returns an error wrapping ErrSchema instead of silently using it.
// Up, ImportGoose and ImportLegacy call it first, so calling it yourself is
// only needed to create the table without migrating.
func (m *Migrator) Install(ctx context.Context, db DB) error {
	if _, err := db.ExecContext(ctx, m.createSQL); err != nil {
		hint := ""
		if m.strict && strings.Contains(strings.ToLower(err.Error()), "syntax") {
			hint = " (STRICT is SQLite syntax; use WithStrict(false) on other databases)"
		}
		return fmt.Errorf("sqlmigrate: create migrations table: %w%s", err, hint)
	}
	exists, err := m.check(ctx, db)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: table %q is missing right after it was created", ErrSchema, m.table)
	}
	return nil
}

// Verify checks that the migrations table exists with the columns Schema
// describes, without changing anything, for apps that copy the SQL into
// their own migrations. It returns an error wrapping ErrSchema for a missing
// table or other columns, with what was found, and the driver's error when
// the database cannot be read.
//
// With STRICT on (the default) it compares column names, types, NOT NULL
// and the primary key through PRAGMA table_info. With WithStrict(false) it
// only checks that version, name, checksum and applied_at can be selected.
func (m *Migrator) Verify(ctx context.Context, db DB) error {
	exists, err := m.check(ctx, db)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: table %q does not exist", ErrSchema, m.table)
	}
	return nil
}

// wantColumns is the column list of Schema, in order.
func wantColumns() []string {
	return []string{
		"version INTEGER NOT NULL PRIMARY KEY",
		"name TEXT NOT NULL",
		"checksum TEXT NOT NULL",
		"applied_at INTEGER NOT NULL",
	}
}

// check reports whether the migrations table exists; it returns an error
// wrapping ErrSchema when it exists with other columns.
func (m *Migrator) check(ctx context.Context, db DB) (bool, error) {
	if !m.strict {
		return m.probe(ctx, db)
	}
	schema, table, qualified := strings.Cut(m.table, ".")
	args := "'" + schema + "'"
	if qualified {
		args = "'" + table + "', '" + schema + "'"
	}
	rows, err := db.QueryContext(ctx, `SELECT name, type, "notnull", pk FROM pragma_table_info(`+args+`) ORDER BY cid`)
	if err != nil {
		return false, fmt.Errorf("sqlmigrate: inspect migrations table: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var found []string
	for rows.Next() {
		var (
			name, typ string
			notNull   bool
			pk        int
		)
		if err := rows.Scan(&name, &typ, &notNull, &pk); err != nil {
			return false, fmt.Errorf("sqlmigrate: inspect migrations table: %w", err)
		}
		found = append(found, describeColumn(name, strings.ToUpper(typ), notNull, pk))
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("sqlmigrate: inspect migrations table: %w", err)
	}
	if len(found) == 0 {
		return false, nil
	}
	want := strings.Join(wantColumns(), ", ")
	if strings.Join(found, ", ") != want {
		return true, fmt.Errorf("%w: table %q has columns (%s), want (%s); "+
			"use WithTable to pick another name, or rename it and adopt it with ImportLegacy",
			ErrSchema, m.table, strings.Join(found, ", "), want)
	}
	return true, nil
}

func describeColumn(name, typ string, notNull bool, pk int) string {
	s := name + " " + typ
	if notNull {
		s += " NOT NULL"
	}
	if pk > 0 {
		s += " PRIMARY KEY"
	}
	return s
}

// probe is check without STRICT: select the four columns of an empty set.
func (m *Migrator) probe(ctx context.Context, db DB) (bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT version, name, checksum, applied_at FROM "+m.table+" LIMIT 0")
	if err != nil {
		if isMissingTable(err, m.table) {
			return false, nil
		}
		if strings.Contains(strings.ToLower(err.Error()), "column") {
			return true, fmt.Errorf("%w: table %q: %w; use WithTable to pick another name, or adopt it with ImportLegacy",
				ErrSchema, m.table, err)
		}
		return false, fmt.Errorf("sqlmigrate: inspect migrations table: %w", err)
	}
	_ = rows.Close()
	return true, nil
}
