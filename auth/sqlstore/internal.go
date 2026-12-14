package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// micros maps the zero time to 0, the "not set" of the schema.
func micros(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return sqlitedb.Micros(t)
}

func fromMicros(us int64) time.Time {
	if us == 0 {
		return time.Time{}
	}
	return sqlitedb.FromMicros(us)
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
