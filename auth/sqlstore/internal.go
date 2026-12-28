package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// querier is the part of a transaction the stores use. It is identical to
// the Querier of auth/session, auth/token and ratelimit, so a value of any
// of those types can be passed where a querier is wanted.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// rowScanner is what *sql.Row and *sql.Rows share.
type rowScanner interface{ Scan(dest ...any) error }

// millis maps the zero time to 0, the "not set" of the schema.
func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return sqlitedb.Millis(t)
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return sqlitedb.FromMillis(ms)
}

// wrap adds the operation to a non-nil error, keeping it matchable with
// errors.Is and errors.As.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("sqlstore: %s: %w", op, err)
}

// write runs fn in a write transaction of db named name.
func write(ctx context.Context, db *sqlitedb.DB, name string, fn func(q querier) error) error {
	return wrap(name, db.Tx(ctx, name, func(tx *sqlitedb.Tx) error { return fn(tx) }))
}

// read runs fn in a read transaction of db named name.
func read(ctx context.Context, db *sqlitedb.DB, name string, fn func(q querier) error) error {
	return wrap(name, db.ReadTx(ctx, name, func(tx *sqlitedb.Tx) error { return fn(tx) }))
}

// touchExec runs a last-use write: one autocommit UPDATE on the writer
// connection, not a [sqlitedb.DB.Tx], so that a busy database is not retried
// and the call waits for the write lock for at most one busy timeout. It
// returns the number of rows changed; the error is not yet wrapped.
func touchExec(ctx context.Context, db *sqlitedb.DB, query string, args ...any) (int64, error) {
	n, err := execCount(ctx, db.Write(), query, args...)
	db.Health().Observe(err) // as DB.Tx does for its writes
	return n, err
}

// requireRow turns "no row changed" into missing.
func requireRow(res sql.Result, err error, missing error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err //nolint:wrapcheck // wrapped by the caller
	}
	if n == 0 {
		return missing
	}
	return nil
}

// exists reports whether the query returns a row.
func exists(ctx context.Context, q querier, query string, args ...any) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err //nolint:wrapcheck // wrapped by the caller
}

// execCount runs a statement and returns the number of rows it changed.
func execCount(ctx context.Context, q querier, query string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected() //nolint:wrapcheck // wrapped by the caller
}

// purgeBatch is how many rows one purge transaction deletes, so that a large
// backlog never holds the single writer for long.
const purgeBatch = 1000

// deleteBatched deletes the rows of table matching where (with args) in
// batches of purgeBatch, each in its own write transaction, and returns the
// total. It stops early when ctx ends.
func deleteBatched(ctx context.Context, db *sqlitedb.DB, name, table, where string, args ...any) (int64, error) {
	query := "DELETE FROM " + table + " WHERE rowid IN (SELECT rowid FROM " + table + " WHERE " + where + " LIMIT ?)"
	var total int64
	for {
		var n int64
		err := write(ctx, db, name, func(q querier) error {
			var err error
			n, err = execCount(ctx, q, query, append(slices.Clip(args), purgeBatch)...)
			return err
		})
		if err != nil {
			return total, err // n may count rows that were rolled back
		}
		total += n
		if n < purgeBatch {
			return total, nil
		}
	}
}

// isDuplicate reports whether err is a UNIQUE or PRIMARY KEY violation. Other
// constraint failures (NOT NULL, ...) are not duplicates and stay plain
// errors.
func isDuplicate(err error) bool {
	if err == nil || !sqlitedb.IsConstraint(err) {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "PRIMARY KEY constraint failed")
}
