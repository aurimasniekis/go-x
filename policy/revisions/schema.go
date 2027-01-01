package revisions

import (
	"context"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Default table names.
const (
	// DefaultRevisionsTable is the default table of document versions.
	DefaultRevisionsTable = "revisions"
	// DefaultHeadsTable is the default table that holds, per name, the latest
	// number and the active one.
	DefaultHeadsTable = "revision_heads"
)

const schemaRevisions = `CREATE TABLE IF NOT EXISTS revisions (
    name       TEXT    NOT NULL,
    number     INTEGER NOT NULL CHECK (number >= 1),
    digest     TEXT    NOT NULL,
    content    BLOB    NOT NULL,
    author     TEXT    NOT NULL,
    note       TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (name, number)
) STRICT;
`

const schemaHeads = `CREATE TABLE IF NOT EXISTS revision_heads (
    name         TEXT    NOT NULL PRIMARY KEY,
    latest       INTEGER NOT NULL CHECK (latest >= 1),
    active       INTEGER CHECK (active BETWEEN 1 AND latest),
    sequence     INTEGER NOT NULL CHECK (sequence >= 0),
    activated_at INTEGER
) STRICT;
`

// Schema is the SQL that creates the tables under their default names. It is
// idempotent: run it with [Install], or put it in a migration and check the
// result with [Verify]. For other names use [SchemaFor].
//
// Both tables are STRICT. content is the document as given, digest is
// "sha256:" and the hex SHA-256 of it, times are INTEGER Unix milliseconds in
// UTC. CHECK constraints refuse numbers and sequences that cannot be. latest is the highest number ever appended under the name, so numbers
// are not reused after pruning; active and activated_at are NULL, and sequence
// 0, until the first activation.
const Schema = schemaRevisions + schemaHeads

// Tables names the tables. An empty field means the default.
type Tables struct {
	// Revisions is the table of document versions.
	Revisions string
	// Heads is the table of latest and active numbers.
	Heads string
}

const createPrefix = "CREATE TABLE IF NOT EXISTS "

// ddl returns schema, which creates the table def, with the table name. Only
// the name after CREATE TABLE is replaced, so a custom name may contain a
// default one.
func ddl(schema, def, name string) string {
	return strings.Replace(schema, createPrefix+def+" ", createPrefix+name+" ", 1)
}

// SchemaFor returns [Schema] for the table names of opts. It returns an error
// wrapping [ErrInvalidOption] for an invalid option.
func SchemaFor(opts ...Option) (string, error) {
	c, err := newConfig(opts)
	if err != nil {
		return "", err
	}
	return ddl(schemaRevisions, DefaultRevisionsTable, c.tables.Revisions) +
		ddl(schemaHeads, DefaultHeadsTable, c.tables.Heads), nil
}

type table struct {
	name, ddl string
	columns   []sqlitedb.Column
}

func (t Tables) specs() []table {
	return []table{
		{t.Revisions, ddl(schemaRevisions, DefaultRevisionsTable, t.Revisions), []sqlitedb.Column{
			{Name: "name", Type: "TEXT", NotNull: true, PK: 1},
			{Name: "number", Type: "INTEGER", NotNull: true, PK: 2},
			{Name: "digest", Type: "TEXT", NotNull: true},
			{Name: "content", Type: "BLOB", NotNull: true},
			{Name: "author", Type: "TEXT", NotNull: true},
			{Name: "note", Type: "TEXT", NotNull: true},
			{Name: "created_at", Type: "INTEGER", NotNull: true},
		}},
		{t.Heads, ddl(schemaHeads, DefaultHeadsTable, t.Heads), []sqlitedb.Column{
			{Name: "name", Type: "TEXT", NotNull: true, PK: 1},
			{Name: "latest", Type: "INTEGER", NotNull: true},
			{Name: "active", Type: "INTEGER"},
			{Name: "sequence", Type: "INTEGER", NotNull: true},
			{Name: "activated_at", Type: "INTEGER"},
		}},
	}
}

// Install creates the tables and verifies them, in one transaction. It is safe
// to call on every start. A table of the same name with other columns, or one
// that is not STRICT, is an error wrapping [ErrSchemaMismatch] and nothing is
// changed. A nil db or an invalid option is an error wrapping
// [ErrInvalidOption].
func Install(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("revisions: install: nil database: %w", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return fmt.Errorf("revisions: install: %w", err)
	}
	err = db.Tx(ctx, "revisions.install", func(tx *sqlitedb.Tx) error {
		for _, t := range c.tables.specs() {
			if err := sqlitedb.EnsureTable(ctx, tx, t.name, t.ddl, t.columns); err != nil {
				return err
			}
			if err := checkStrict(ctx, tx, t.name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("revisions: install: %w", err)
	}
	return nil
}

// Verify checks that the tables exist with the columns of [Schema] and are
// STRICT, for applications that copy the SQL into their own migrations. As
// [sqlitedb.VerifyTable], it does not compare defaults, CHECK constraints or
// indexes. It returns an error wrapping [ErrTableMissing], [ErrSchemaMismatch]
// or, for a nil db or an invalid option, [ErrInvalidOption].
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("revisions: verify: nil database: %w", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return fmt.Errorf("revisions: verify: %w", err)
	}
	err = db.ReadTx(ctx, "revisions.verify", func(tx *sqlitedb.Tx) error {
		for _, t := range c.tables.specs() {
			if err := sqlitedb.VerifyTable(ctx, tx, t.name, t.columns); err != nil {
				return err
			}
			if err := checkStrict(ctx, tx, t.name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("revisions: verify: %w", err)
	}
	return nil
}

func checkStrict(ctx context.Context, tx *sqlitedb.Tx, name string) error {
	var strict bool
	err := tx.QueryRowContext(ctx, "SELECT strict FROM pragma_table_list(?) WHERE schema = 'main'", name).Scan(&strict)
	if err != nil {
		return fmt.Errorf("table %q: read strict flag: %w", name, err)
	}
	if !strict {
		return fmt.Errorf("%w: table %q is not STRICT", ErrSchemaMismatch, name)
	}
	return nil
}
