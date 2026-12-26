package settings

import (
	"context"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Default table names.
const (
	// DefaultSectionsTable is the default table of section values.
	DefaultSectionsTable = "settings_sections"
	// DefaultSecretsTable is the default table of sealed secrets.
	DefaultSecretsTable = "settings_secrets"
)

const schemaSections = `CREATE TABLE IF NOT EXISTS settings_sections (
    name       TEXT    NOT NULL PRIMARY KEY,
    value      TEXT    NOT NULL,
    version    INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;
`

const schemaSecrets = `CREATE TABLE IF NOT EXISTS settings_secrets (
    id         TEXT    NOT NULL PRIMARY KEY,
    section    TEXT    NOT NULL,
    name       TEXT    NOT NULL,
    sealed     BLOB    NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (section, name)
) STRICT;
`

// Schema is the SQL that creates the tables under their default names. It is
// idempotent: run it with [Install], or put it in a migration and check the
// result with [Verify]. For other names use [SchemaFor].
//
// Both tables are STRICT. value is the section's values as a JSON object,
// version starts at 1 and rises with every write, updated_at is INTEGER Unix
// milliseconds in UTC. A secret's id is "section/name" and sealed holds the
// output of the [Sealer] only.
const Schema = schemaSections + schemaSecrets

// Tables names the tables. An empty field means the default.
type Tables struct {
	// Sections is the table of section values.
	Sections string
	// Secrets is the table of sealed secrets.
	Secrets string
}

// DefaultTables returns [Tables] with the default names.
func DefaultTables() Tables {
	return Tables{Sections: DefaultSectionsTable, Secrets: DefaultSecretsTable}
}

func (t Tables) check() error {
	for _, n := range []string{t.Sections, t.Secrets} {
		if !identRE.MatchString(n) {
			return fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalidOption, n)
		}
	}
	if strings.EqualFold(t.Sections, t.Secrets) {
		return fmt.Errorf("%w: both tables are named %q", ErrInvalidOption, t.Secrets)
	}
	return nil
}

func (t Tables) replacer() *strings.Replacer {
	return strings.NewReplacer(DefaultSectionsTable, t.Sections, DefaultSecretsTable, t.Secrets)
}

// SchemaFor returns [Schema] for the table names of opts. It returns an error
// wrapping [ErrInvalidOption] for an invalid option.
func SchemaFor(opts ...Option) (string, error) {
	c, err := newConfig(opts)
	if err != nil {
		return "", err
	}
	return c.tables.replacer().Replace(Schema), nil
}

type table struct {
	name, ddl string
	columns   []sqlitedb.Column
}

func (t Tables) specs() []table {
	r := t.replacer()
	return []table{
		{t.Sections, r.Replace(schemaSections), []sqlitedb.Column{
			{Name: "name", Type: "TEXT", NotNull: true, PK: 1},
			{Name: "value", Type: "TEXT", NotNull: true},
			{Name: "version", Type: "INTEGER", NotNull: true},
			{Name: "updated_at", Type: "INTEGER", NotNull: true},
		}},
		{t.Secrets, r.Replace(schemaSecrets), []sqlitedb.Column{
			{Name: "id", Type: "TEXT", NotNull: true, PK: 1},
			{Name: "section", Type: "TEXT", NotNull: true},
			{Name: "name", Type: "TEXT", NotNull: true},
			{Name: "sealed", Type: "BLOB", NotNull: true},
			{Name: "updated_at", Type: "INTEGER", NotNull: true},
		}},
	}
}

// Install creates the tables and verifies them, in one transaction. It is safe
// to call on every start. A table of the same name with other columns, or one
// that is not STRICT, returns an error wrapping [ErrSchemaMismatch] and
// nothing is changed. A nil db or an invalid option returns an error wrapping
// [ErrInvalidOption].
func Install(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("settings: install: nil database: %w", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return fmt.Errorf("settings: install: %w", err)
	}
	err = db.Tx(ctx, "settings.install", func(tx *sqlitedb.Tx) error {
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
		return fmt.Errorf("settings: install: %w", err)
	}
	return nil
}

// Verify checks that the tables exist with the columns of [Schema] and are
// STRICT, for applications that copy the SQL into their own migrations. It
// returns an error wrapping [ErrTableMissing], [ErrSchemaMismatch] or, for a
// nil db or an invalid option, [ErrInvalidOption].
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("settings: verify: nil database: %w", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return fmt.Errorf("settings: verify: %w", err)
	}
	err = db.ReadTx(ctx, "settings.verify", func(tx *sqlitedb.Tx) error {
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
		return fmt.Errorf("settings: verify: %w", err)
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
