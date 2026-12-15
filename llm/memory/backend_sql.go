package memory

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"strconv"
	"strings"
	"time"
)

// SQLDialect describes the SQL differences between databases that [SQL]
// cares about: placeholders and column types.
type SQLDialect struct {
	// Name is for messages only.
	Name string
	// Dollar selects $1, $2 placeholders instead of ?.
	Dollar bool
	// TextType is the column type of scopes and hashes (indexed). It must
	// hold [MaxScopeBytes] bytes.
	TextType string
	// BlobType is the column type of content.
	BlobType string
	// IntType is the column type of times (Unix milliseconds). Empty means
	// BIGINT. SQLite's INTEGER holds 64 bits; in Postgres and MySQL INTEGER
	// has only 32, so those dialects use BIGINT.
	IntType string
	// TableOptions is appended after the closing parenthesis of every
	// CREATE TABLE, for example " STRICT" in SQLite.
	TableOptions string
}

// DialectSQLite is the default dialect and the one the module's tests run
// against. Its tables are STRICT, which needs SQLite 3.37 or newer.
func DialectSQLite() SQLDialect {
	return SQLDialect{Name: "sqlite", TextType: "TEXT", BlobType: "BLOB", IntType: "INTEGER", TableOptions: " STRICT"}
}

// DialectPostgres uses $n placeholders and BYTEA content.
func DialectPostgres() SQLDialect {
	return SQLDialect{Name: "postgres", Dollar: true, TextType: "TEXT", BlobType: "BYTEA", IntType: "BIGINT"}
}

// DialectMySQL uses VARCHAR(600) ASCII keys (long enough for
// [MaxScopeBytes], and within InnoDB's index key limit) and LONGBLOB
// content.
func DialectMySQL() SQLDialect {
	return SQLDialect{Name: "mysql", TextType: "VARCHAR(600) CHARACTER SET ascii COLLATE ascii_bin", BlobType: "LONGBLOB", IntType: "BIGINT"}
}

// SQL is a [database/sql] backend implementing [Blobs], [BlobLister] and
// [Heads], with no driver dependency: the caller opens the *sql.DB with the
// driver of its choice. Create it with [NewSQL] and create its tables with
// [SQL.CreateTables] (or the statements from [SQL.Schema], checked with
// [SQL.Verify]).
//
// Tables, with the default prefix "memory_":
//
//	memory_blobs(scope, sum, data, touched_at)  primary key (scope, sum)
//	memory_heads(scope, rev)                    primary key (scope)
//
// touched_at is INTEGER milliseconds since the Unix epoch. Versions before
// this one stored nanoseconds in a column named touched; see the module
// CHANGELOG for the migration SQL.
//
// Swap is a conditional UPDATE (or an INSERT that the primary key makes
// fail when another writer was first), so several hosts can share one
// database. SQL is safe for concurrent use.
type SQL struct {
	db      *sql.DB
	dialect SQLDialect
	prefix  string
}

// SQLOption configures [NewSQL].
type SQLOption func(*SQL)

// WithSQLDialect sets the dialect (default [DialectSQLite]). The Postgres
// and MySQL dialects use the same statements but are not tested here.
func WithSQLDialect(d SQLDialect) SQLOption { return func(s *SQL) { s.dialect = d } }

// WithSQLTablePrefix sets the table name prefix (default "memory_"): the
// tables are named <prefix>blobs and <prefix>heads. It must be letters,
// digits and underscores.
func WithSQLTablePrefix(p string) SQLOption { return func(s *SQL) { s.prefix = p } }

// NewSQL returns a backend over db. It returns an error wrapping
// [ErrInvalidOption] for a nil db, an invalid table prefix or an incomplete
// dialect.
func NewSQL(db *sql.DB, opts ...SQLOption) (*SQL, error) {
	s := &SQL{db: db, dialect: DialectSQLite(), prefix: "memory_"}
	for _, o := range opts {
		o(s)
	}
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	if s.dialect.TextType == "" || s.dialect.BlobType == "" {
		return nil, fmt.Errorf("%w: incomplete SQL dialect", ErrInvalidOption)
	}
	for _, c := range s.prefix {
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return nil, fmt.Errorf("%w: table prefix %q", ErrInvalidOption, s.prefix)
		}
	}
	return s, nil
}

// Schema returns the CREATE TABLE statements for the dialect.
func (s *SQL) Schema() []string {
	t, b, i, o := s.dialect.TextType, s.dialect.BlobType, s.dialect.IntType, s.dialect.TableOptions
	if i == "" {
		i = "BIGINT"
	}
	return []string{
		"CREATE TABLE IF NOT EXISTS " + s.prefix + "blobs (scope " + t + " NOT NULL, sum " + t +
			" NOT NULL, data " + b + " NOT NULL, touched_at " + i + " NOT NULL DEFAULT 0, PRIMARY KEY (scope, sum))" + o,
		"CREATE TABLE IF NOT EXISTS " + s.prefix + "heads (scope " + t + " NOT NULL PRIMARY KEY, rev " + t + " NOT NULL)" + o,
	}
}

// tableColumns lists each table's columns, in the order [SQL.Schema] makes
// them.
func (s *SQL) tableColumns() [][2]string {
	return [][2]string{
		{s.prefix + "blobs", "scope, sum, data, touched_at"},
		{s.prefix + "heads", "scope, rev"},
	}
}

// CreateTables creates the tables from [SQL.Schema] that do not exist yet,
// then runs [SQL.Verify]. A table of the same name with different columns
// (for example one from before times were stored in milliseconds) is not
// replaced: CreateTables returns an error wrapping [ErrSchemaMismatch].
func (s *SQL) CreateTables(ctx context.Context) error {
	for _, q := range s.Schema() {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("memory: create tables: %w", err)
		}
	}
	return s.Verify(ctx)
}

// Verify checks that the tables exist and have the columns of [SQL.Schema],
// for applications that copy the schema into their own migrations. It
// returns an error wrapping [ErrSchemaMismatch] naming the table when one is
// missing or has different columns. It checks column names only, not types
// or the unit of stored times: see the CHANGELOG to migrate old data.
func (s *SQL) Verify(ctx context.Context) error {
	for _, tc := range s.tableColumns() {
		//nolint:gosec // table and column names are constants and the validated prefix
		rows, err := s.db.QueryContext(ctx, "SELECT "+tc[1]+" FROM "+tc[0]+" WHERE 1 = 0")
		if err != nil {
			return fmt.Errorf("%w: table %s must have columns (%s): %w", ErrSchemaMismatch, tc[0], tc[1], err)
		}
		_ = rows.Close()
	}
	return nil
}

// q rewrites ? placeholders for the dialect.
func (s *SQL) q(query string) string {
	if !s.dialect.Dollar {
		return query
	}
	var b strings.Builder
	n := 0
	for _, c := range query {
		if c == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

func (s *SQL) scopeKey(scope Scope) (string, error) {
	if err := checkBackendScope(scope); err != nil {
		return "", err
	}
	return scope.String(), nil
}

func (s *SQL) exists(ctx context.Context, scope string, h string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, s.q("SELECT 1 FROM "+s.prefix+"blobs WHERE scope = ? AND sum = ?"), scope, h).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("memory: %w", err)
	}
	return true, nil
}

// Put implements [Blobs]. A row that already exists is left alone.
func (s *SQL) Put(ctx context.Context, scope Scope, sm [32]byte, data []byte) error {
	k, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	h := hexOf(sm)
	if ok, err := s.exists(ctx, k, h); err != nil || ok {
		return err
	}
	if data == nil {
		data = []byte{}
	}
	_, err = s.db.ExecContext(ctx, s.q("INSERT INTO "+s.prefix+"blobs (scope, sum, data, touched_at) VALUES (?, ?, ?, 0)"), k, h, data)
	if err != nil {
		if ok, err2 := s.exists(ctx, k, h); err2 == nil && ok {
			return nil // a concurrent writer stored it first
		}
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

// Get implements [Blobs], verifying the content.
func (s *SQL) Get(ctx context.Context, scope Scope, sm [32]byte) ([]byte, error) {
	k, err := s.scopeKey(scope)
	if err != nil {
		return nil, err
	}
	var data []byte
	err = s.db.QueryRowContext(ctx, s.q("SELECT data FROM "+s.prefix+"blobs WHERE scope = ? AND sum = ?"), k, hexOf(sm)).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: blob %s in %s", ErrNotFound, hexOf(sm), scope)
	}
	if err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	if hashOf(data) != sm {
		return nil, fmt.Errorf("%w: blob %s in %s", ErrCorrupt, hexOf(sm), scope)
	}
	return data, nil
}

// List implements [BlobLister], in sum order.
func (s *SQL) List(ctx context.Context, scope Scope) iter.Seq2[[32]byte, error] {
	return func(yield func([32]byte, error) bool) {
		k, err := s.scopeKey(scope)
		if err != nil {
			yield(sum{}, err)
			return
		}
		rows, err := s.db.QueryContext(ctx, s.q("SELECT sum FROM "+s.prefix+"blobs WHERE scope = ? ORDER BY sum"), k)
		if err != nil {
			yield(sum{}, fmt.Errorf("memory: %w", err))
			return
		}
		var sums []sum
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				_ = rows.Close()
				yield(sum{}, fmt.Errorf("memory: %w", err))
				return
			}
			var sm sum
			if b, err := hex.DecodeString(h); err == nil && len(b) == 32 {
				copy(sm[:], b)
				sums = append(sums, sm)
			}
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			yield(sum{}, fmt.Errorf("memory: %w", err))
			return
		}
		for _, sm := range sums {
			if !yield(sm, nil) {
				return
			}
		}
	}
}

// Touch implements [BlobLister] with a conditional UPDATE of the touched_at
// column (Unix milliseconds, so the time is truncated to a millisecond).
func (s *SQL) Touch(ctx context.Context, scope Scope, sm [32]byte, at time.Time) error {
	k, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	h := hexOf(sm)
	ms := at.UnixMilli()
	res, err := s.db.ExecContext(ctx, s.q("UPDATE "+s.prefix+"blobs SET touched_at = ? WHERE scope = ? AND sum = ? AND touched_at < ?"), ms, k, h, ms)
	if err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("memory: %w", err)
	} else if n > 0 {
		return nil
	}
	ok, err := s.exists(ctx, k, h)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: blob %s in %s", ErrNotFound, h, scope)
	}
	return nil // already touched at or after at
}

// Delete implements [BlobLister] with one conditional DELETE.
func (s *SQL) Delete(ctx context.Context, scope Scope, sm [32]byte, before time.Time) (bool, error) {
	k, err := s.scopeKey(scope)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, s.q("DELETE FROM "+s.prefix+"blobs WHERE scope = ? AND sum = ? AND touched_at < ?"), k, hexOf(sm), before.UnixMilli())
	if err != nil {
		return false, fmt.Errorf("memory: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("memory: %w", err)
	}
	return n > 0, nil
}

// Head implements [Heads].
func (s *SQL) Head(ctx context.Context, scope Scope) (string, error) {
	k, err := s.scopeKey(scope)
	if err != nil {
		return "", err
	}
	var rev string
	err = s.db.QueryRowContext(ctx, s.q("SELECT rev FROM "+s.prefix+"heads WHERE scope = ?"), k).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: %w", err)
	}
	return rev, nil
}

// Swap implements [Heads] with a conditional UPDATE, or an INSERT for a
// scope without a head.
func (s *SQL) Swap(ctx context.Context, scope Scope, old, next string) error {
	k, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	if next == "" {
		return fmt.Errorf("%w: empty next revision", ErrInvalidOption)
	}
	if old == "" {
		_, err := s.db.ExecContext(ctx, s.q("INSERT INTO "+s.prefix+"heads (scope, rev) VALUES (?, ?)"), k, next)
		if err == nil {
			return nil
		}
		if cur, err2 := s.Head(ctx, scope); err2 == nil && cur != "" {
			return fmt.Errorf("%w: %s", ErrHeadMoved, scope)
		}
		return fmt.Errorf("memory: %w", err)
	}
	res, err := s.db.ExecContext(ctx, s.q("UPDATE "+s.prefix+"heads SET rev = ? WHERE scope = ? AND rev = ?"), next, k, old)
	if err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrHeadMoved, scope)
	}
	return nil
}
