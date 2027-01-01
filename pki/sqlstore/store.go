package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Querier is what the Tx methods write through: *sqlitedb.Tx, *sql.Tx,
// *sql.Conn and *sql.DB satisfy it.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store is a [ca.Store] in a SQLite table. Create it with [New]. It is safe
// for concurrent use, also by several processes sharing the database file.
type Store struct {
	db  *sqlitedb.DB
	cfg config
}

var (
	_ ca.Store = (*Store)(nil)
	_ ca.Store = (*TxView)(nil)
)

// synchronousFull is the value of PRAGMA synchronous for FULL; EXTRA is
// higher.
const synchronousFull = 2

// New returns the store over db, whose table must exist (see [Install] and
// [Schema]). Pass the same [WithTable] option as to [Install].
//
// It reads PRAGMA synchronous on db.Write() and returns an error wrapping
// [ErrNotDurable] below FULL, unless [WithWeakDurability] is given: a power
// loss could undo a revocation that was reported as saved. It does not see a
// pragma that is changed afterwards, nor the level of a [Querier] from
// another handle. The read waits for the writer connection, so do not call
// New inside a write transaction.
//
// It also returns an error wrapping [ErrInvalidOption] for a nil db or an
// invalid option, and the database's error if the pragma cannot be read.
func New(ctx context.Context, db *sqlitedb.DB, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return nil, err
	}
	if !c.weak {
		var level int
		if err := db.Write().QueryRowContext(ctx, "PRAGMA synchronous").Scan(&level); err != nil {
			return nil, fmt.Errorf("sqlstore: read synchronous: %w", err)
		}
		if level < synchronousFull {
			return nil, fmt.Errorf("%w: synchronous is %d, want FULL (%d) or EXTRA", ErrNotDurable, level, synchronousFull)
		}
	}
	return &Store{db: db, cfg: c}, nil
}

// Load implements [ca.Store]. It returns a nil document and version 0, without
// an error, for a domain that has none, and an error wrapping [ca.ErrCorrupt]
// for a row with a version below 1.
func (s *Store) Load(ctx context.Context, domain string) ([]byte, int64, error) {
	return s.LoadTx(ctx, s.db.Read(), domain)
}

// Save implements [ca.Store] in a write transaction of its own. It returns an
// error wrapping [ca.ErrConflict] when the stored version is not have.
func (s *Store) Save(ctx context.Context, domain string, doc []byte, have int64) error {
	return s.db.Tx(ctx, "sqlstore.save", func(tx *sqlitedb.Tx) error {
		return s.SaveTx(ctx, tx, domain, doc, have)
	})
}

// Domains implements [ca.Store], in sorted (byte) order.
func (s *Store) Domains(ctx context.Context) ([]string, error) {
	return s.DomainsTx(ctx, s.db.Read())
}

// LoadTx is [Store.Load] through q, so it sees what q's transaction has
// written. It returns an error wrapping [ErrInvalidOption] for a nil q.
func (s *Store) LoadTx(ctx context.Context, q Querier, domain string) ([]byte, int64, error) {
	if q == nil {
		return nil, 0, fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	var doc []byte
	var version int64
	err := q.QueryRowContext(ctx, "SELECT doc, version FROM "+s.cfg.table+" WHERE domain = ?", domain).
		Scan(&doc, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("sqlstore: load %q: %w", domain, err)
	}
	// Only a table made without the CHECK of Schema can hold one, and to
	// ca.Manager version 0 means that there is no document.
	if version < 1 {
		return nil, 0, fmt.Errorf("sqlstore: load %q: %w: version %d", domain, ca.ErrCorrupt, version)
	}
	return doc, version, nil
}

// SaveTx is [Store.Save] through q: the document commits or rolls back with
// q's transaction. It does not begin, commit or roll back anything. Use a
// transaction for q: outside one, the driver can report a canceled context
// for a save that took effect.
//
// It returns an error wrapping [ca.ErrConflict] when the stored version is not
// have, without changing anything, and one wrapping [ErrInvalidOption] for a
// nil q.
//
// The new version is the clock's time in Unix milliseconds, or have+1 if that
// is not higher (1 or more for a new row). So a row that was deleted and
// created again, or restored to an older version, does not repeat a version
// that an older writer holds, as long as the clock has passed that version.
// With a clock that went back or stands still, versions can repeat.
func (s *Store) SaveTx(ctx context.Context, q Querier, domain string, doc []byte, have int64) error {
	if q == nil {
		return fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	if doc == nil { // a nil slice binds NULL
		doc = []byte{}
	}
	now := sqlitedb.Millis(s.cfg.now())
	var res sql.Result
	var err error
	if have == 0 {
		res, err = q.ExecContext(ctx, "INSERT INTO "+s.cfg.table+
			" (domain, version, doc, updated_at) VALUES (?, ?, ?, ?) ON CONFLICT (domain) DO NOTHING",
			domain, max(1, now), doc, now)
	} else {
		res, err = q.ExecContext(ctx, "UPDATE "+s.cfg.table+
			" SET doc = ?, version = max(version + 1, ?), updated_at = ? WHERE domain = ? AND version = ?",
			doc, now, now, domain, have)
	}
	if err != nil {
		return fmt.Errorf("sqlstore: save %q: %w", domain, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlstore: save %q: %w", domain, err)
	}
	if n != 1 {
		return fmt.Errorf("sqlstore: save %q over version %d: %w", domain, have, ca.ErrConflict)
	}
	return nil
}

// DomainsTx is [Store.Domains] through q. It returns an error wrapping
// [ErrInvalidOption] for a nil q.
func (s *Store) DomainsTx(ctx context.Context, q Querier) ([]string, error) {
	if q == nil {
		return nil, fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	rows, err := q.QueryContext(ctx, "SELECT domain FROM "+s.cfg.table+" ORDER BY domain")
	if err != nil {
		return nil, fmt.Errorf("sqlstore: domains: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, fmt.Errorf("sqlstore: domains: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlstore: domains: %w", err)
	}
	return out, nil
}

// InTx returns a [ca.Store] that reads and writes through q. Give it to a new
// ca.Manager to change a CA in the same transaction as the application's own
// rows, and drop both when the transaction ends: a Manager keeps what it
// saved, also when the save is rolled back afterwards.
//
// q must be a transaction, not a pool. Give that Manager the options of the
// service's other Manager and ca.WithMaxStateAge(time.Nanosecond): it then
// reads the store again at every use, and once a *sqlitedb.Tx or *sql.Tx has
// ended that fails, so that a Manager kept too long returns [ca.ErrStale]. The
// age is measured with the Manager's clock: with a ca.WithClock that stands
// still, a kept Manager does not go stale.
func (s *Store) InTx(q Querier) *TxView { return &TxView{store: s, q: q} }

// TxView is a [Store] bound to one transaction. Create it with [Store.InTx].
// It is as safe for concurrent use as its Querier.
type TxView struct {
	store *Store
	q     Querier
}

// Load implements [ca.Store] with [Store.LoadTx].
func (v *TxView) Load(ctx context.Context, domain string) ([]byte, int64, error) {
	return v.store.LoadTx(ctx, v.q, domain)
}

// Save implements [ca.Store] with [Store.SaveTx].
func (v *TxView) Save(ctx context.Context, domain string, doc []byte, have int64) error {
	return v.store.SaveTx(ctx, v.q, domain, doc, have)
}

// Domains implements [ca.Store] with [Store.DomainsTx].
func (v *TxView) Domains(ctx context.Context) ([]string, error) {
	return v.store.DomainsTx(ctx, v.q)
}
