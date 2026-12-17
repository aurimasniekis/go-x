package sqlidempotency

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/humakit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// ErrInvalidOption is returned for an invalid argument, such as a nil
// database or an invalid table name or TTL.
var ErrInvalidOption = errors.New("sqlidempotency: invalid option")

const (
	// DefaultTable is the default name of the table of [Store].
	DefaultTable = "http_idempotency"
	// DefaultTTL is how long a [Store] keeps a record unless [WithTTL] says
	// otherwise. It equals humakit.DefaultIdempotencyTTL.
	DefaultTTL = humakit.DefaultIdempotencyTTL

	// purgeBatch is how many rows one purge transaction deletes, so that a
	// large backlog never holds the single writer for long.
	purgeBatch = 1000
	// maxTableName is the longest table name accepted, in bytes.
	maxTableName = 64
)

// Schema is the SQL that creates the table under its default name
// [DefaultTable]. It is idempotent (every statement is IF NOT EXISTS): run it
// with [Install], or copy it into the service's own migrations and check the
// result with [Verify]. For another name use [SchemaFor] or [WithTable].
//
// The table is STRICT (SQLite 3.37 or newer). key is the fixed-length opaque
// key made by humakit.Idempotent, request_hash the digest of the request that
// ran and body the JSON encoding of its result. created_at and expires_at are
// INTEGER Unix milliseconds in UTC; a record is gone once expires_at is not
// after the current time.
const Schema = `CREATE TABLE IF NOT EXISTS http_idempotency (
    key          TEXT    NOT NULL PRIMARY KEY,
    request_hash BLOB    NOT NULL,
    body         BLOB    NOT NULL,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS http_idempotency_expires ON http_idempotency (expires_at);
`

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// columns lists the columns [Schema] creates, as [Verify] and [Install] check
// them.
func columns() []sqlitedb.Column {
	return []sqlitedb.Column{
		{Name: "key", Type: "TEXT", NotNull: true, PK: 1},
		{Name: "request_hash", Type: "BLOB", NotNull: true},
		{Name: "body", Type: "BLOB", NotNull: true},
		{Name: "created_at", Type: "INTEGER", NotNull: true},
		{Name: "expires_at", Type: "INTEGER", NotNull: true},
	}
}

// Option configures [New], [Install], [Verify] and [SchemaFor]. Options that
// do not apply to a function (the TTL and clock for [Install]) are accepted
// and ignored, so one option list can be shared.
type Option func(*config) error

type config struct {
	table string
	ttl   time.Duration
	now   func() time.Time
}

func newConfig(opts []Option) (config, error) {
	c := config{table: DefaultTable, ttl: DefaultTTL, now: time.Now}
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
// [ErrInvalidOption].
func WithTable(name string) Option {
	return func(c *config) error {
		if !identRE.MatchString(name) || len(name) > maxTableName {
			return fmt.Errorf("%w: table name %q is not a plain identifier of at most %d bytes", ErrInvalidOption, name, maxTableName)
		}
		c.table = name
		return nil
	}
}

// WithTTL sets how long records live; the default is [DefaultTTL]. A ttl that
// is not positive makes [New] return an error wrapping [ErrInvalidOption].
func WithTTL(ttl time.Duration) Option {
	return func(c *config) error {
		if ttl <= 0 {
			return fmt.Errorf("%w: ttl must be positive", ErrInvalidOption)
		}
		c.ttl = ttl
		return nil
	}
}

// WithClock sets the clock used to expire records; the default is [time.Now].
// A nil now makes [New] return an error wrapping [ErrInvalidOption].
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return fmt.Errorf("%w: clock must not be nil", ErrInvalidOption)
		}
		c.now = now
		return nil
	}
}

// SchemaFor returns [Schema] with the table name (and the index name derived
// from it) of the [WithTable] option. It returns an error wrapping
// [ErrInvalidOption] for an invalid name.
func SchemaFor(opts ...Option) (string, error) {
	c, err := newConfig(opts)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(Schema, DefaultTable, c.table), nil
}

// Install creates the table and its index if they do not exist, in one
// transaction. It fails with an error wrapping [sqlitedb.ErrSchemaMismatch]
// when a table of that name exists with other columns, and with one wrapping
// [ErrInvalidOption] for a nil db or an invalid option. It is safe to call on
// every start.
func Install(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("sqlidempotency: install: nil database: %w", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return fmt.Errorf("sqlidempotency: install: %w", err)
	}
	ddl := strings.ReplaceAll(Schema, DefaultTable, c.table)
	err = db.Tx(ctx, "sqlidempotency.install", func(tx *sqlitedb.Tx) error {
		return sqlitedb.EnsureTable(ctx, tx, c.table, ddl, columns())
	})
	if err != nil {
		return fmt.Errorf("sqlidempotency: install schema: %w", err)
	}
	return nil
}

// Verify checks that the table exists in db with the columns of [Schema], for
// applications that copy the SQL into their own migrations. It returns nil
// when they match, an error wrapping [sqlitedb.ErrTableMissing] or
// [sqlitedb.ErrSchemaMismatch] naming the differences otherwise, and one
// wrapping [ErrInvalidOption] for a nil db or an invalid option. It compares
// column names, types, NOT NULL and the primary key, not indexes or STRICT.
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	if db == nil {
		return fmt.Errorf("sqlidempotency: verify: nil database: %w", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return fmt.Errorf("sqlidempotency: verify: %w", err)
	}
	if err := sqlitedb.VerifyTable(ctx, db.Read(), c.table, columns()); err != nil {
		return fmt.Errorf("sqlidempotency: verify: %w", err)
	}
	return nil
}

// Store is a humakit.IdempotencyStore in a SQLite table, so records survive
// restarts and are shared by every process using the database. Create it with
// [New]. It is safe for concurrent use.
type Store struct {
	db  *sqlitedb.DB
	cfg config
}

var _ humakit.IdempotencyStore = (*Store)(nil)

// New returns the store over db, whose table must exist (see [Install] and
// [Schema]). Pass the same [WithTable] option as to [Install]. It returns an
// error wrapping [ErrInvalidOption] for a nil db or an invalid option.
func New(db *sqlitedb.DB, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("sqlidempotency: nil database: %w", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return nil, fmt.Errorf("sqlidempotency: %w", err)
	}
	return &Store{db: db, cfg: c}, nil
}

// Get returns the record of key, and false when there is none or it has
// expired. Expired rows are not deleted here: see [Store.Purge].
func (s *Store) Get(ctx context.Context, key string) (humakit.IdempotencyRecord, bool, error) {
	var rec humakit.IdempotencyRecord
	err := s.db.Read().QueryRowContext(ctx,
		"SELECT request_hash, body FROM "+s.cfg.table+" WHERE key = ? AND expires_at > ?",
		key, sqlitedb.Millis(s.cfg.now())).Scan(&rec.RequestHash, &rec.Body)
	if errors.Is(err, sql.ErrNoRows) {
		return humakit.IdempotencyRecord{}, false, nil
	}
	if err != nil {
		return humakit.IdempotencyRecord{}, false, fmt.Errorf("sqlidempotency: get: %w", err)
	}
	return rec, true, nil
}

// Put stores the record of key until the TTL has passed, replacing any
// earlier record of the key, expired or not.
func (s *Store) Put(ctx context.Context, key string, rec humakit.IdempotencyRecord) error {
	now := s.cfg.now()
	hash, body := rec.RequestHash, rec.Body
	if hash == nil { // a nil slice binds NULL, which the NOT NULL columns refuse
		hash = []byte{}
	}
	if body == nil {
		body = []byte{}
	}
	err := s.db.Tx(ctx, "sqlidempotency.put", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+s.cfg.table+` (key, request_hash, body, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET request_hash = excluded.request_hash, body = excluded.body,
				created_at = excluded.created_at, expires_at = excluded.expires_at`,
			key, hash, body, sqlitedb.Millis(now), sqlitedb.Millis(now.Add(s.cfg.ttl)))
		return err
	})
	if err != nil {
		return fmt.Errorf("sqlidempotency: put: %w", err)
	}
	return nil
}

// Purge deletes the expired records and returns how many it deleted. Nothing
// else deletes rows, so run it from a periodic job, for example every few
// minutes; it is safe to run concurrently with the store and in several
// processes. It deletes in batches of 1000 rows, each in its own write
// transaction, and stops early, returning the count so far, when ctx ends or
// a batch fails.
func (s *Store) Purge(ctx context.Context) (int64, error) {
	query := "DELETE FROM " + s.cfg.table + " WHERE rowid IN (SELECT rowid FROM " + s.cfg.table + " WHERE expires_at <= ? LIMIT ?)"
	cutoff := sqlitedb.Millis(s.cfg.now())
	var total int64
	for {
		var n int64
		err := s.db.Tx(ctx, "sqlidempotency.purge", func(tx *sqlitedb.Tx) error {
			res, err := tx.ExecContext(ctx, query, cutoff, purgeBatch)
			if err != nil {
				return err
			}
			n, err = res.RowsAffected()
			return err //nolint:wrapcheck // wrapped below
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("sqlidempotency: purge: %w", err)
		}
		if n < purgeBatch {
			return total, nil
		}
	}
}
