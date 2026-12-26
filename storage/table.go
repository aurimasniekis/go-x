package storage

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// batchSize is how many rows one cleanup transaction deletes, so that the
// single writer is never held for long.
const batchSize = 1000

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Table is a [Source] over the rows of one SQLite table. Use it as the
// Source of a [Category]: [New] binds it to the database, and its methods
// return an error wrapping [ErrInvalidOption] until then. The table may be
// with or without rowid; views and virtual tables are not supported.
//
// Names must be plain identifiers ([A-Za-z_][A-Za-z0-9_]*).
//
// Cleanup deletes the oldest rows first, at most 1000 per transaction, so a
// failure leaves the earlier transactions done; its Result counts them. Rows
// that foreign keys or triggers remove along with them are not counted.
//
// A preview and the cleanup confirming it remove the same rows as long as no
// row becomes eligible in between with a time before the cutoff. So pick the
// column set when a row becomes removable, such as finished_at, not
// created_at.
type Table struct {
	// Name is the table.
	Name string
	// TimeColumn ages the rows: INTEGER Unix milliseconds. A row whose time
	// is 0, negative or NULL has no time and is never removed.
	TimeColumn string
	// SizeColumns are the columns whose stored bytes make up Bytes. With none,
	// Bytes is 0.
	SizeColumns []string
	// Where is an SQL condition that a row must meet to be removed, to keep
	// live rows safe, for example "state IN ('done', 'failed')". It is put
	// into the statements as it is: write it as a constant in your program
	// and never build it from input. It takes no parameters. Empty means
	// every row with an old enough time. Usage counts all rows regardless.
	Where string
}

// Usage returns an error wrapping [ErrInvalidOption]: a Table works once
// [New] has bound it.
func (Table) Usage(context.Context) (Usage, error) { return Usage{}, unbound() }

// Cleanup returns an error wrapping [ErrInvalidOption]: a Table works once
// [New] has bound it.
func (Table) Cleanup(context.Context, time.Time, bool) (Result, error) {
	return Result{}, unbound()
}

type boundTable struct {
	db *sqlitedb.DB
	t  Table
}

func bindTable(db *sqlitedb.DB, t Table) (boundTable, error) {
	if db == nil {
		return boundTable{}, invalid("a table source needs a database")
	}
	t.SizeColumns = slices.Clone(t.SizeColumns)
	for _, n := range append([]string{t.Name, t.TimeColumn}, t.SizeColumns...) {
		if !identRE.MatchString(n) {
			return boundTable{}, invalid("table %q: %q is not a plain identifier", t.Name, n)
		}
	}
	return boundTable{db: db, t: t}, nil
}

// quote quotes an identifier with backticks: unlike double quotes, SQLite
// never reads a backticked name it does not know as a string.
func quote(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }

// size is the SQL for the content bytes of one row.
func (b boundTable) size() string {
	if len(b.t.SizeColumns) == 0 {
		return "0"
	}
	parts := make([]string, len(b.t.SizeColumns))
	for i, c := range b.t.SizeColumns {
		parts[i] = "IFNULL(octet_length(" + quote(c) + "), 0)"
	}
	return strings.Join(parts, " + ")
}

// eligible is the condition of the rows a cleanup removes; its parameter is
// the cutoff.
func (b boundTable) eligible() string {
	at := quote(b.t.TimeColumn)
	cond := at + " > 0 AND " + at + " < ?"
	if b.t.Where != "" {
		// The newline ends a trailing line comment in Where.
		cond += " AND (" + b.t.Where + "\n)"
	}
	return cond
}

// Usage implements [Source].
func (b boundTable) Usage(ctx context.Context) (Usage, error) {
	at := quote(b.t.TimeColumn)
	query := "SELECT COUNT(*), IFNULL(SUM(" + b.size() + "), 0), IFNULL(MIN(CASE WHEN " + at + " > 0 THEN " + at +
		" END), 0) FROM " + quote(b.t.Name)
	var (
		u      Usage
		oldest int64
	)
	if err := b.db.Read().QueryRowContext(ctx, query).Scan(&u.Count, &u.Bytes, &oldest); err != nil {
		return Usage{}, fmt.Errorf("storage: measure table %s: %w", b.t.Name, err)
	}
	if oldest > 0 {
		u.Oldest = sqlitedb.FromMillis(oldest)
	}
	return u, nil
}

// Cleanup implements [Source].
func (b boundTable) Cleanup(ctx context.Context, before time.Time, dryRun bool) (Result, error) {
	res := Result{Before: before, DryRun: dryRun}
	cutoff := sqlitedb.Millis(before)
	if dryRun {
		query := "SELECT COUNT(*), IFNULL(SUM(" + b.size() + "), 0) FROM " + quote(b.t.Name) + " WHERE " + b.eligible()
		if err := b.db.Read().QueryRowContext(ctx, query, cutoff).Scan(&res.Count, &res.Bytes); err != nil {
			return res, fmt.Errorf("storage: measure table %s: %w", b.t.Name, err)
		}
		return res, nil
	}
	for {
		var selected, deleted, size int64
		err := b.db.Tx(ctx, "storage.cleanup", func(tx *sqlitedb.Tx) error {
			var err error
			selected, deleted, size, err = b.deleteBatch(ctx, tx, cutoff)
			return err
		})
		if err != nil {
			return res, fmt.Errorf("storage: delete from table %s: %w", b.t.Name, err)
		}
		res.Count += deleted
		if deleted > 0 {
			res.Bytes += size
		}
		// A trigger can keep rows from being deleted; stop when none goes.
		if selected < batchSize || deleted == 0 {
			return res, nil
		}
	}
}

// deleteBatch deletes up to batchSize eligible rows, oldest first, and
// returns how many it selected, how many it deleted and the bytes of the
// selected ones.
func (b boundTable) deleteBatch(ctx context.Context, tx *sqlitedb.Tx, cutoff int64) (selected, deleted, size int64, err error) {
	key, err := b.key(ctx, tx)
	if err != nil {
		return 0, 0, 0, err
	}
	table := quote(b.t.Name)
	batch := "(" + key + ") IN (SELECT " + key + " FROM " + table + " WHERE " + b.eligible() +
		" ORDER BY " + quote(b.t.TimeColumn) + ", " + key + " LIMIT ?)"
	err = tx.QueryRowContext(ctx, "SELECT COUNT(*), IFNULL(SUM("+b.size()+"), 0) FROM "+table+" WHERE "+batch,
		cutoff, batchSize).Scan(&selected, &size)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("measure batch: %w", err)
	}
	if selected == 0 {
		return 0, 0, 0, nil
	}
	r, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE "+batch, cutoff, batchSize)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("delete batch: %w", err)
	}
	if deleted, err = r.RowsAffected(); err != nil {
		return 0, 0, 0, fmt.Errorf("delete batch: %w", err)
	}
	return selected, deleted, size, nil
}

// key returns the columns that identify a row: the rowid, or the primary key
// of a WITHOUT ROWID table.
func (b boundTable) key(ctx context.Context, tx *sqlitedb.Tx) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.name FROM pragma_table_list AS t, pragma_table_info(t.name) AS c
		WHERE t.schema = 'main' AND t.name = ? COLLATE NOCASE AND t.wr = 1 AND c.pk > 0 ORDER BY c.pk`, b.t.Name)
	if err != nil {
		return "", fmt.Errorf("read the primary key: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return "", fmt.Errorf("read the primary key: %w", err)
		}
		cols = append(cols, quote(name))
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read the primary key: %w", err)
	}
	if len(cols) == 0 {
		return "_rowid_", nil
	}
	return strings.Join(cols, ", "), nil
}
