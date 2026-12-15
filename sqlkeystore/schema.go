package sqlkeystore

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
	// ErrTableMissing means a key store table does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means a table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)

// Schema is the SQL that creates the key store's tables under their default
// names, [DefaultTables]. It is idempotent (every statement is IF NOT
// EXISTS) and holds several statements separated by semicolons: run it with
// [Install], or put it in a migration and check the result with [Verify].
// For other table names use [SchemaFor].
//
// keyring_keys has one row per key: purpose and version (the primary key),
// wrapper_id, wrapped (NULL once the key is retired), created_at and
// retired_at (NULL while in use). keyring_canary has at most one row (id is
// always 1). Both tables are STRICT and every time is an INTEGER of Unix
// milliseconds in UTC.
const Schema = `CREATE TABLE IF NOT EXISTS keyring_keys (
    purpose    TEXT    NOT NULL,
    version    INTEGER NOT NULL CHECK (version > 0),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB,
    created_at INTEGER NOT NULL,
    retired_at INTEGER,
    PRIMARY KEY (purpose, version)
) STRICT;
CREATE TABLE IF NOT EXISTS keyring_canary (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB    NOT NULL
) STRICT;
`

// Tables names the two tables of a key store. The zero value is not valid;
// use [DefaultTables] or two plain SQL identifiers ([A-Za-z_][A-Za-z0-9_]*)
// that differ from each other.
type Tables struct {
	// Keys is the table of wrapped data keys.
	Keys string
	// Canary is the table of the canary.
	Canary string
}

// DefaultTables are the table names of [Schema].
var DefaultTables = Tables{Keys: "keyring_keys", Canary: "keyring_canary"} //nolint:gochecknoglobals // read-only defaults

var tableRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var (
	keysColumns = []sqlitedb.Column{ //nolint:gochecknoglobals // read-only table description
		{Name: "purpose", Type: "TEXT", NotNull: true, PK: 1},
		{Name: "version", Type: "INTEGER", NotNull: true, PK: 2},
		{Name: "wrapper_id", Type: "TEXT", NotNull: true},
		{Name: "wrapped", Type: "BLOB"},
		{Name: "created_at", Type: "INTEGER", NotNull: true},
		{Name: "retired_at", Type: "INTEGER"},
	}
	canaryColumns = []sqlitedb.Column{ //nolint:gochecknoglobals // read-only table description
		{Name: "id", Type: "INTEGER", NotNull: true, PK: 1},
		{Name: "wrapper_id", Type: "TEXT", NotNull: true},
		{Name: "wrapped", Type: "BLOB", NotNull: true},
	}
)

// check returns an error wrapping [ErrInvalidOption] when a name is not a
// plain identifier or both names are equal.
func (t Tables) check() error {
	for _, n := range []string{t.Keys, t.Canary} {
		if !tableRE.MatchString(n) {
			return fmt.Errorf("sqlkeystore: table name %q is not a plain identifier: %w", n, ErrInvalidOption)
		}
	}
	if strings.EqualFold(t.Keys, t.Canary) {
		return fmt.Errorf("sqlkeystore: both tables are named %q: %w", t.Keys, ErrInvalidOption)
	}
	return nil
}

// SchemaFor returns [Schema] for the tables t. It returns an error wrapping
// [ErrInvalidOption] when a name is not a plain SQL identifier.
func SchemaFor(t Tables) (string, error) {
	if err := t.check(); err != nil {
		return "", err
	}
	return strings.NewReplacer(
		"keyring_keys", t.Keys,
		"keyring_canary", t.Canary,
	).Replace(Schema), nil
}

// Install creates the key store's tables under their default names and
// verifies them. It is safe to call on every start. When a table of that
// name already exists with other columns, or without STRICT (a database from
// before milliseconds), it returns an error wrapping [ErrSchemaMismatch] and
// changes nothing: see the migration guide. Other errors are the
// database's, wrapped. [Tables.Install] takes other names.
func Install(ctx context.Context, db *sqlitedb.DB) error { return DefaultTables.Install(ctx, db) }

// Install is [Install] for the tables t. It returns an error wrapping
// [ErrInvalidOption] when db is nil or a name is not a plain identifier.
func (t Tables) Install(ctx context.Context, db *sqlitedb.DB) error {
	if db == nil {
		return fmt.Errorf("sqlkeystore: install: nil database: %w", ErrInvalidOption)
	}
	ddl, err := SchemaFor(t)
	if err != nil {
		return err
	}
	err = db.Tx(ctx, "sqlkeystore.install", func(tx *sqlitedb.Tx) error {
		if err := sqlitedb.EnsureTable(ctx, tx, t.Keys, ddlOf(ddl, 0), keysColumns); err != nil {
			return err
		}
		if err := sqlitedb.EnsureTable(ctx, tx, t.Canary, ddlOf(ddl, 1), canaryColumns); err != nil {
			return err
		}
		return t.checkStrict(ctx, tx)
	})
	if err != nil {
		return fmt.Errorf("sqlkeystore: install: %w", err)
	}
	return nil
}

// ddlOf returns statement i of a two-statement schema script.
func ddlOf(script string, i int) string {
	parts := strings.SplitN(script, ";\n", 2)
	return parts[i]
}

// Verify checks that the default tables exist with the columns of [Schema]
// and are STRICT. Apps that copy [Schema] into their own migrations call it
// afterwards. It returns an error wrapping [ErrTableMissing] or
// [ErrSchemaMismatch], or a database error. [Tables.Verify] takes other
// names.
func Verify(ctx context.Context, db *sqlitedb.DB) error { return DefaultTables.Verify(ctx, db) }

// Verify is [Verify] for the tables t. It returns an error wrapping
// [ErrInvalidOption] when db is nil or a name is not a plain identifier.
func (t Tables) Verify(ctx context.Context, db *sqlitedb.DB) error {
	if db == nil {
		return fmt.Errorf("sqlkeystore: verify: nil database: %w", ErrInvalidOption)
	}
	if err := t.check(); err != nil {
		return err
	}
	err := db.ReadTx(ctx, "sqlkeystore.verify", func(tx *sqlitedb.Tx) error {
		if err := sqlitedb.VerifyTable(ctx, tx, t.Keys, keysColumns); err != nil {
			return err
		}
		if err := sqlitedb.VerifyTable(ctx, tx, t.Canary, canaryColumns); err != nil {
			return err
		}
		return t.checkStrict(ctx, tx)
	})
	if err != nil {
		return fmt.Errorf("sqlkeystore: verify: %w", err)
	}
	return nil
}

// checkStrict fails with [ErrSchemaMismatch] when a table is not STRICT. The
// columns of a pre-milliseconds table are identical to the current ones, so
// this is what makes Install refuse it.
func (t Tables) checkStrict(ctx context.Context, tx *sqlitedb.Tx) error {
	for _, n := range []string{t.Keys, t.Canary} {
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
