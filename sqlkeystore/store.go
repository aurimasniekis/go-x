package sqlkeystore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Store is a [keyring.KeyStore] over a SQLite database. Create the tables
// with [Install] first. A Store keeps no state besides its database, so it
// is safe for concurrent use, and so is the database file across processes:
// every write is a single transaction that SQLite serializes.
//
// The store follows the keyring contract: duplicate keys and stale
// compare-and-swap writes return [keyring.ErrConflict], missing keys
// [keyring.ErrNotFound], and a done context an error wrapping ctx.Err()
// with nothing changed. Other errors are the database's, wrapped.
type Store struct {
	db     *sqlitedb.DB
	tables Tables
}

var _ keyring.KeyStore = (*Store)(nil)

// Option configures a [Store].
type Option func(*Store)

// WithTables sets the tables a [Store] uses. The default is
// [DefaultTables]. Create them with [Tables.Install] under the same names.
// New panics when a name is not a plain SQL identifier.
func WithTables(t Tables) Option { return func(s *Store) { s.tables = t } }

// New returns a Store over db. It panics if db is nil or if the table names
// given with [WithTables] are not plain SQL identifiers.
func New(db *sqlitedb.DB, opts ...Option) *Store {
	if db == nil {
		panic("sqlkeystore: New with a nil database")
	}
	s := &Store{db: db, tables: DefaultTables}
	for _, o := range opts {
		o(s)
	}
	if err := s.tables.check(); err != nil {
		panic(err.Error())
	}
	return s
}

// check returns an error wrapping ctx.Err() when ctx is done.
func check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("sqlkeystore: %w", err)
	}
	return nil
}

// Keys returns every key, retired ones included, ordered by purpose and
// version.
func (s *Store) Keys(ctx context.Context) ([]keyring.Key, error) {
	if err := check(ctx); err != nil {
		return nil, err
	}
	var keys []keyring.Key
	err := s.db.ReadTx(ctx, "sqlkeystore.keys", func(tx *sqlitedb.Tx) error {
		keys = keys[:0] // the function may run again after a busy retry
		rows, err := tx.QueryContext(ctx, `SELECT purpose, version, wrapper_id, wrapped, created_at, retired_at
FROM `+s.tables.Keys+` ORDER BY purpose, version`)
		if err != nil {
			return err
		}
		defer rows.Close() //nolint:errcheck // read-only cursor
		for rows.Next() {
			var (
				k       keyring.Key
				purpose string
				created int64
				retired sql.Null[int64]
			)
			if err := rows.Scan(&purpose, &k.Version, &k.WrapperID, &k.Wrapped, &created, &retired); err != nil {
				return fmt.Errorf("scan: %w", err)
			}
			k.Purpose = keyring.Purpose(purpose)
			k.CreatedAt = sqlitedb.FromMillis(created)
			if retired.Valid {
				k.RetiredAt = sqlitedb.FromMillis(retired.V)
			}
			keys = append(keys, k)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sqlkeystore: list keys: %w", err)
	}
	return keys, nil
}

// CreateKey stores k. It returns [keyring.ErrConflict] when a key with the
// same purpose and version exists, retired or not, and an error wrapping
// [keyring.ErrMalformed] for version 0.
func (s *Store) CreateKey(ctx context.Context, k keyring.Key) error {
	if err := check(ctx); err != nil {
		return err
	}
	if k.Version == 0 {
		return fmt.Errorf("sqlkeystore: create key %q: version 0: %w", k.Purpose, keyring.ErrMalformed)
	}
	var retired sql.Null[int64]
	if !k.RetiredAt.IsZero() {
		retired = sql.Null[int64]{V: sqlitedb.Millis(k.RetiredAt), Valid: true}
	}
	err := s.db.Tx(ctx, "sqlkeystore.create-key", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO `+s.tables.Keys+` (purpose, version, wrapper_id, wrapped, created_at, retired_at)
VALUES (?, ?, ?, ?, ?, ?)`, string(k.Purpose), k.Version, k.WrapperID, slices.Clone(k.Wrapped), sqlitedb.Millis(k.CreatedAt), retired)
		return err
	})
	switch {
	case err == nil:
		return nil
	case sqlitedb.IsConstraint(err):
		return fmt.Errorf("sqlkeystore: create key %q version %d: %w", k.Purpose, k.Version, keyring.ErrConflict)
	}
	return fmt.Errorf("sqlkeystore: create key %q version %d: %w", k.Purpose, k.Version, err)
}

// RetireKey sets RetiredAt to at and erases the wrapped key. It returns
// [keyring.ErrNotFound] when the key does not exist and nil without
// changes when it is already retired.
func (s *Store) RetireKey(ctx context.Context, p keyring.Purpose, version uint32, at time.Time) error {
	if err := check(ctx); err != nil {
		return err
	}
	err := s.db.Tx(ctx, "sqlkeystore.retire-key", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE `+s.tables.Keys+` SET retired_at = ?, wrapped = NULL
WHERE purpose = ? AND version = ? AND retired_at IS NULL`, sqlitedb.Millis(at), string(p), version)
		if err != nil {
			return err
		}
		if changed, err := rowsChanged(res); err != nil || changed {
			return err
		}
		return keyMissing(ctx, tx, s.tables.Keys, p, version)
	})
	if err != nil {
		return fmt.Errorf("sqlkeystore: retire key %q version %d: %w", p, version, err)
	}
	return nil
}

// RewrapKey replaces the wrapper ID and wrapped key if the key's wrapper ID
// is fromWrapperID and it is not retired. It returns [keyring.ErrNotFound]
// when the key does not exist and [keyring.ErrConflict] when it is retired
// or its wrapper ID differs.
func (s *Store) RewrapKey(ctx context.Context, p keyring.Purpose, version uint32, fromWrapperID, wrapperID string, wrapped []byte) error {
	if err := check(ctx); err != nil {
		return err
	}
	err := s.db.Tx(ctx, "sqlkeystore.rewrap-key", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE `+s.tables.Keys+` SET wrapper_id = ?, wrapped = ?
WHERE purpose = ? AND version = ? AND wrapper_id = ? AND retired_at IS NULL`,
			wrapperID, slices.Clone(wrapped), string(p), version, fromWrapperID)
		if err != nil {
			return err
		}
		if changed, err := rowsChanged(res); err != nil || changed {
			return err
		}
		if err := keyMissing(ctx, tx, s.tables.Keys, p, version); err != nil {
			return err
		}
		return keyring.ErrConflict
	})
	if err != nil {
		return fmt.Errorf("sqlkeystore: rewrap key %q version %d: %w", p, version, err)
	}
	return nil
}

// keyMissing returns [keyring.ErrNotFound] when no key of p and version
// exists, and nil when it does.
func keyMissing(ctx context.Context, tx *sqlitedb.Tx, table string, p keyring.Purpose, version uint32) error {
	var one int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM "+table+" WHERE purpose = ? AND version = ?", string(p), version).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return keyring.ErrNotFound
	case err != nil:
		return fmt.Errorf("find key: %w", err)
	}
	return nil
}

// rowsChanged reports whether res changed at least one row.
func rowsChanged(res sql.Result) (bool, error) {
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected: %w", err)
	}
	return n > 0, nil
}

// Canary returns the canary, or [keyring.ErrNotFound] when there is none.
func (s *Store) Canary(ctx context.Context) (keyring.Canary, error) {
	if err := check(ctx); err != nil {
		return keyring.Canary{}, err
	}
	var c keyring.Canary
	err := s.db.ReadTx(ctx, "sqlkeystore.canary", func(tx *sqlitedb.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT wrapper_id, wrapped FROM "+s.tables.Canary+" WHERE id = 1").Scan(&c.WrapperID, &c.Wrapped)
		if errors.Is(err, sql.ErrNoRows) {
			return keyring.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("scan: %w", err)
		}
		return nil
	})
	if err != nil {
		return keyring.Canary{}, fmt.Errorf("sqlkeystore: read canary: %w", err)
	}
	return c, nil
}

// PutCanary stores c. With an empty fromWrapperID it creates the canary and
// returns [keyring.ErrConflict] if one exists; otherwise it replaces the
// canary only if its wrapper ID is fromWrapperID, and returns
// [keyring.ErrConflict] if not (or if there is none).
func (s *Store) PutCanary(ctx context.Context, c keyring.Canary, fromWrapperID string) error {
	if err := check(ctx); err != nil {
		return err
	}
	err := s.db.Tx(ctx, "sqlkeystore.put-canary", func(tx *sqlitedb.Tx) error {
		if fromWrapperID == "" {
			_, err := tx.ExecContext(ctx, "INSERT INTO "+s.tables.Canary+" (id, wrapper_id, wrapped) VALUES (1, ?, ?)",
				c.WrapperID, slices.Clone(c.Wrapped))
			if sqlitedb.IsConstraint(err) {
				return keyring.ErrConflict
			}
			return err
		}
		res, err := tx.ExecContext(ctx, "UPDATE "+s.tables.Canary+" SET wrapper_id = ?, wrapped = ? WHERE id = 1 AND wrapper_id = ?",
			c.WrapperID, slices.Clone(c.Wrapped), fromWrapperID)
		if err != nil {
			return err
		}
		changed, err := rowsChanged(res)
		if err != nil {
			return err
		}
		if !changed {
			return keyring.ErrConflict
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sqlkeystore: put canary: %w", err)
	}
	return nil
}
