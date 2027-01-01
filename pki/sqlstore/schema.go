package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// ErrInvalidOption is returned for an invalid argument, such as a nil
// database or Querier, or an invalid table name or clock.
var ErrInvalidOption = errors.New("sqlstore: invalid option")

// ErrNotDurable is returned by [New] for a database whose writer does not run
// with synchronous FULL or EXTRA.
var ErrNotDurable = errors.New("sqlstore: database does not sync every commit")

// DefaultTable is the default name of the table.
const DefaultTable = "pki_ca_domains"

// maxTableName is the longest table name accepted, in bytes.
const maxTableName = 64

// Schema is the SQL that creates the table under its default name
// [DefaultTable]. It is idempotent: run it with [Install], or copy it into the
// service's own migrations and check the result with [Verify]. For another
// name use [SchemaFor].
//
// The table is STRICT (SQLite 3.37 or newer). domain is the trust domain's
// name, version grows with every save (see [Store.SaveTx]), doc is the opaque document of
// ca.Manager and updated_at the time of the last save, in Unix milliseconds.
const Schema = `CREATE TABLE IF NOT EXISTS pki_ca_domains (
    domain     TEXT    NOT NULL PRIMARY KEY,
    version    INTEGER NOT NULL CHECK (version >= 1),
    doc        BLOB    NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;
`

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func columns() []sqlitedb.Column {
	return []sqlitedb.Column{
		{Name: "domain", Type: "TEXT", NotNull: true, PK: 1},
		{Name: "version", Type: "INTEGER", NotNull: true},
		{Name: "doc", Type: "BLOB", NotNull: true},
		{Name: "updated_at", Type: "INTEGER", NotNull: true},
	}
}

// Option configures [New], [Install], [Verify] and [SchemaFor]. An option
// that does not apply to a function (the clock for [Install]) is accepted and
// ignored, so one option list can be shared.
type Option func(*config) error

type config struct {
	table string
	now   func() time.Time
	weak  bool
}

func newConfig(opts []Option) (config, error) {
	c := config{table: DefaultTable, now: time.Now}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(&c); err != nil {
			return c, err
		}
	}
	return c, nil
}

// WithTable sets the table name; the default is [DefaultTable]. Pass the same
// option to [Install], [Verify] and [New]. The name must be a plain
// identifier (letters, digits and underscores, not starting with a digit) of
// at most 64 bytes, or the function returns an error wrapping
// [ErrInvalidOption]. An SQL keyword, or a name starting with "sqlite_",
// passes this check, and [Install] then fails with SQLite's error.
func WithTable(name string) Option {
	return func(c *config) error {
		if !identRE.MatchString(name) || len(name) > maxTableName {
			return fmt.Errorf("%w: table name %q is not a plain identifier of at most %d bytes", ErrInvalidOption, name, maxTableName)
		}
		c.table = name
		return nil
	}
}

// WithClock sets the clock of the updated_at column and of the versions (see
// [Store.SaveTx]); the default is [time.Now]. A nil now is refused with an error wrapping [ErrInvalidOption].
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return fmt.Errorf("%w: clock must not be nil", ErrInvalidOption)
		}
		c.now = now
		return nil
	}
}

// WithWeakDurability makes [New] accept a database with synchronous NORMAL or
// OFF, for tests or where the loss is acceptable: a power loss can then undo
// the last saves, a revocation among them.
func WithWeakDurability() Option {
	return func(c *config) error {
		c.weak = true
		return nil
	}
}

// SchemaFor returns [Schema] with the table name of the [WithTable] option.
// It returns an error wrapping [ErrInvalidOption] for an invalid option.
func SchemaFor(opts ...Option) (string, error) {
	c, err := newConfig(opts)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(Schema, DefaultTable, c.table), nil
}

// Install creates the table if it does not exist, in one transaction. It
// fails with an error wrapping [sqlitedb.ErrSchemaMismatch] when a table of
// that name exists with other columns, and with one wrapping
// [ErrInvalidOption] for a nil db or an invalid option. It is safe to call on
// every start.
func Install(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return err
	}
	ddl := strings.ReplaceAll(Schema, DefaultTable, c.table)
	err = db.Tx(ctx, "sqlstore.install", func(tx *sqlitedb.Tx) error {
		return sqlitedb.EnsureTable(ctx, tx, c.table, ddl, columns())
	})
	if err != nil {
		return fmt.Errorf("sqlstore: install schema: %w", err)
	}
	return nil
}

// Verify checks that the table exists in db with the columns of [Schema]. It
// returns nil when they match, an error wrapping [sqlitedb.ErrTableMissing]
// or [sqlitedb.ErrSchemaMismatch] otherwise, and one wrapping
// [ErrInvalidOption] for a nil db or an invalid option. It compares column
// names, types, NOT NULL and the primary key, not CHECK or STRICT.
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return err
	}
	if err := sqlitedb.VerifyTable(ctx, db.Read(), c.table, columns()); err != nil {
		return fmt.Errorf("sqlstore: verify: %w", err)
	}
	return nil
}
