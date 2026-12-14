package sqlkeystore

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// identRE matches the identifiers a [Column] may use.
var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Column describes one SQLite column of values sealed by [keyring.Keyring.Seal].
// The zero Column is invalid.
type Column struct {
	// Table is the table name, a plain SQL identifier.
	Table string
	// IDColumn is the column that identifies a row (a primary key or other
	// unique column), a plain SQL identifier. Its values may be TEXT or
	// INTEGER.
	IDColumn string
	// BlobColumn is the column that holds the sealed values, a plain SQL
	// identifier. NULL and empty values are ignored.
	BlobColumn string
	// Purpose is the keyring purpose the values were sealed for.
	Purpose keyring.Purpose
	// AAD returns the associated data a row's value was sealed with, given
	// its ID column value in text form. When nil, it is
	// [keyring.AAD](Table, BlobColumn, id).
	AAD func(id string) []byte
}

// validate checks the identifiers and the purpose of c.
func (c Column) validate() error {
	for _, name := range []string{c.Table, c.IDColumn, c.BlobColumn} {
		if !identRE.MatchString(name) {
			return fmt.Errorf("%w: %q is not a plain identifier", ErrInvalidColumn, name)
		}
	}
	if c.Purpose == "" {
		return fmt.Errorf("%w: %s.%s has no purpose", ErrInvalidColumn, c.Table, c.BlobColumn)
	}
	return nil
}

// aad returns the associated data of the row with the given ID.
func (c Column) aad(id string) []byte {
	if c.AAD != nil {
		return c.AAD(id)
	}
	return keyring.AAD(c.Table, c.BlobColumn, id)
}

// String names the column for errors.
func (c Column) String() string { return c.Table + "." + c.BlobColumn }

// quote returns name as a quoted SQL identifier. name must have passed
// validation, so it holds no quote character.
func quote(name string) string { return `"` + name + `"` }

// Usage counts the values sealed with one key version.
type Usage struct {
	// Purpose is the keyring purpose of the columns.
	Purpose keyring.Purpose
	// Version is the key version the values name.
	Version uint32
	// Count is how many values were sealed with it, over all columns of
	// the purpose.
	Count int
}

// Report is the outcome of one [ResealColumns] call.
type Report struct {
	// Resealed is how many values this call re-encrypted.
	Resealed int
	// Conflicts is how many values changed between reading and writing and
	// were left for the next call.
	Conflicts int
	// InUse lists, after the call, the key versions that still seal values
	// of the columns, ordered by purpose and version. Versions with a
	// count of 0 are not listed.
	InUse []Usage
	// Done reports that no column holds a value sealed with a version older
	// than the active one: the old versions can be retired. It is false
	// while any such value remains, for example when a batch was smaller
	// than the work.
	Done bool
}

// ResealColumns re-encrypts, for each of cols, up to batch values that are
// sealed with a key version older than the active one of the column's
// purpose, and reports the versions still in use. Call it repeatedly, for
// example from a background job, until [Report.Done]; then retire the old
// versions with [keyring.Keyring.Retire]. It is resumable: every batch is
// committed on its own, a call that fails or is canceled leaves what it
// committed, and the next call continues with what is left. Reload the
// keyring after another process rotated it, so that ActiveVersion is
// current.
//
// Each batch is read, re-sealed in memory with [keyring.Keyring.Reseal]
// and written back in one transaction with a compare-and-swap on the old
// value, so a concurrent update of a row is never overwritten (it counts in
// [Report.Conflicts]). Table and column names are validated as plain
// identifiers and quoted; values only travel as parameters.
//
// It returns an error wrapping [ErrInvalidColumn] for an invalid column
// (before any change), [ErrInvalidOption] when batch is below 1 and
// [keyring.ErrUnknownPurpose] when the keyring has no keys for a column's
// purpose. A value that cannot be opened (wrong AAD, malformed, unloaded
// version) stops the call with the keyring's error naming the column and
// row; the returned Report then holds the work done so far. Database and
// context errors are wrapped.
func ResealColumns(ctx context.Context, db *sqlitedb.DB, kr *keyring.Keyring, cols []Column, batch int) (Report, error) {
	var rep Report
	if batch < 1 {
		return rep, fmt.Errorf("sqlkeystore: reseal: batch %d: %w", batch, ErrInvalidOption)
	}
	if db == nil || kr == nil {
		return rep, fmt.Errorf("sqlkeystore: reseal: nil database or keyring: %w", ErrInvalidOption)
	}
	for _, c := range cols {
		if err := c.validate(); err != nil {
			return rep, err
		}
	}
	for _, c := range cols {
		n, conflicts, err := resealColumn(ctx, db, kr, c, batch)
		rep.Resealed += n
		rep.Conflicts += conflicts
		if err != nil {
			return rep, err
		}
	}
	usage, err := VersionsInUse(ctx, db, cols)
	if err != nil {
		return rep, err
	}
	rep.InUse = usage
	rep.Done = !slices.ContainsFunc(usage, func(u Usage) bool { return u.Version < kr.ActiveVersion(u.Purpose) })
	return rep, nil
}

// staleRow is a value to reseal.
type staleRow struct {
	id       any
	old, new []byte
}

// resealColumn reseals one batch of c.
func resealColumn(ctx context.Context, db *sqlitedb.DB, kr *keyring.Keyring, c Column, batch int) (resealed, conflicts int, err error) {
	active := kr.ActiveVersion(c.Purpose)
	if active == 0 {
		return 0, 0, fmt.Errorf("sqlkeystore: reseal %s: purpose %q: %w", c, c.Purpose, keyring.ErrUnknownPurpose)
	}
	rows, err := staleRows(ctx, db, c, active, batch)
	if err != nil {
		return 0, 0, err
	}
	for i := range rows {
		rows[i].new, err = kr.Reseal(c.Purpose, c.aad(idString(rows[i].id)), rows[i].old)
		if err != nil {
			return 0, 0, fmt.Errorf("sqlkeystore: reseal %s row %s: %w", c, idString(rows[i].id), err)
		}
	}
	if len(rows) == 0 {
		return 0, 0, nil
	}
	query := "UPDATE " + quote(c.Table) + " SET " + quote(c.BlobColumn) + " = ? WHERE " + quote(c.IDColumn) + " = ? AND " + quote(c.BlobColumn) + " = ?"
	err = db.Tx(ctx, "sqlkeystore.reseal", func(tx *sqlitedb.Tx) error {
		resealed, conflicts = 0, 0 // the function may run again after a busy retry
		for _, r := range rows {
			res, err := tx.ExecContext(ctx, query, r.new, r.id, r.old)
			if err != nil {
				return err
			}
			changed, err := rowsChanged(res)
			if err != nil {
				return err
			}
			if changed {
				resealed++
			} else {
				conflicts++
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("sqlkeystore: reseal %s: write: %w", c, err)
	}
	return resealed, conflicts, nil
}

// staleRows reads up to limit values of c sealed with a version below
// active. The values start with a format byte and the big-endian key
// version, so SQLite can compare the version bytes.
func staleRows(ctx context.Context, db *sqlitedb.DB, c Column, active uint32, limit int) ([]staleRow, error) {
	blob := quote(c.BlobColumn)
	query := "SELECT " + quote(c.IDColumn) + ", " + blob + " FROM " + quote(c.Table) +
		" WHERE " + blob + " IS NOT NULL AND length(" + blob + ") >= ? AND substr(" + blob + ", 2, 4) < ?" +
		" ORDER BY " + quote(c.IDColumn) + " LIMIT ?"
	var out []staleRow
	err := db.ReadTx(ctx, "sqlkeystore.reseal-read", func(tx *sqlitedb.Tx) error {
		out = out[:0]
		rows, err := tx.QueryContext(ctx, query, keyring.SealOverhead, binary.BigEndian.AppendUint32(nil, active), limit)
		if err != nil {
			return err
		}
		defer rows.Close() //nolint:errcheck // read-only cursor
		for rows.Next() {
			var r staleRow
			if err := rows.Scan(&r.id, &r.old); err != nil {
				return fmt.Errorf("scan: %w", err)
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sqlkeystore: reseal %s: read: %w", c, err)
	}
	return out, nil
}

// idString returns the text form of an ID column value.
func idString(v any) string {
	switch id := v.(type) {
	case string:
		return id
	case []byte:
		return string(id)
	case int64:
		return strconv.FormatInt(id, 10)
	default:
		return fmt.Sprint(id)
	}
}

// VersionsInUse counts, for each purpose of cols, the values sealed with
// each key version, over all columns of that purpose, ordered by purpose and
// version. NULL and empty values are not counted. Use it to check that a
// version is unused before [keyring.Keyring.Retire]; it reads every column
// with one grouped query and no row data leaves the database.
//
// It returns an error wrapping [ErrInvalidColumn] for an invalid column,
// and one wrapping [keyring.ErrMalformed] naming the column when a value is
// not a sealed value (too short, an unknown format or version 0): such a
// value cannot be proven unused, so fix or remove it first. Database and
// context errors are wrapped.
func VersionsInUse(ctx context.Context, db *sqlitedb.DB, cols []Column) ([]Usage, error) {
	if db == nil {
		return nil, fmt.Errorf("sqlkeystore: versions in use: nil database: %w", ErrInvalidOption)
	}
	for _, c := range cols {
		if err := c.validate(); err != nil {
			return nil, err
		}
	}
	counts := map[Usage]int{}
	for _, c := range cols {
		if err := countVersions(ctx, db, c, counts); err != nil {
			return nil, err
		}
	}
	out := make([]Usage, 0, len(counts))
	for u, n := range counts {
		u.Count = n
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b Usage) int {
		return cmp.Or(cmp.Compare(a.Purpose, b.Purpose), cmp.Compare(a.Version, b.Version))
	})
	return out, nil
}

// countVersions adds the values of c, by version, to counts.
func countVersions(ctx context.Context, db *sqlitedb.DB, c Column, counts map[Usage]int) error {
	blob := quote(c.BlobColumn)
	query := "SELECT substr(" + blob + ", 1, 5), count(*), min(length(" + blob + ")) FROM " + quote(c.Table) +
		" WHERE " + blob + " IS NOT NULL AND length(" + blob + ") > 0 GROUP BY 1"
	local := map[uint32]int{}
	err := db.ReadTx(ctx, "sqlkeystore.versions", func(tx *sqlitedb.Tx) error {
		clear(local) // the function may run again after a busy retry
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close() //nolint:errcheck // read-only cursor
		for rows.Next() {
			var (
				head   []byte
				n      int
				minLen int
			)
			if err := rows.Scan(&head, &n, &minLen); err != nil {
				return fmt.Errorf("scan: %w", err)
			}
			if len(head) < 5 || head[0] != 0x01 || minLen < keyring.SealOverhead || binary.BigEndian.Uint32(head[1:]) == 0 {
				return fmt.Errorf("%d values are not sealed values: %w", n, keyring.ErrMalformed)
			}
			local[binary.BigEndian.Uint32(head[1:])] += n
		}
		return rows.Err()
	})
	if err != nil {
		return fmt.Errorf("sqlkeystore: versions in use of %s: %w", c, err)
	}
	for v, n := range local {
		counts[Usage{Purpose: c.Purpose, Version: v}] += n
	}
	return nil
}
