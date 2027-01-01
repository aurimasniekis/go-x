package auditbuffer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// usageSchema counts the undelivered rows and their bytes in the same
// transaction that changes them, so the limits survive a restart without a
// scan. {t} is the table of events.
const usageSchema = `CREATE TABLE IF NOT EXISTS {t}_usage (
    id     INTEGER PRIMARY KEY CHECK (id = 1),
    events INTEGER NOT NULL,
    bytes  INTEGER NOT NULL
) STRICT;
CREATE TRIGGER IF NOT EXISTS {t}_usage_insert AFTER INSERT ON {t}
WHEN NEW.published_at IS NULL
BEGIN
    UPDATE {t}_usage SET events = events + 1, bytes = bytes + length(NEW.payload);
END;
CREATE TRIGGER IF NOT EXISTS {t}_usage_published AFTER UPDATE OF published_at ON {t}
WHEN OLD.published_at IS NULL AND NEW.published_at IS NOT NULL
BEGIN
    UPDATE {t}_usage SET events = events - 1, bytes = bytes - length(OLD.payload);
END;
CREATE TRIGGER IF NOT EXISTS {t}_usage_delete AFTER DELETE ON {t}
WHEN OLD.published_at IS NULL
BEGIN
    UPDATE {t}_usage SET events = events - 1, bytes = bytes - length(OLD.payload);
END;`

// triggers are the suffixes of the triggers of usageSchema.
var triggers = []string{"_usage_insert", "_usage_published", "_usage_delete"} //nolint:gochecknoglobals // read-only table description

// usageColumns are the columns of the table of counts.
var usageColumns = []sqlitedb.Column{ //nolint:gochecknoglobals // read-only table description
	{Name: "id", Type: "INTEGER", PK: 1},
	{Name: "events", Type: "INTEGER", NotNull: true},
	{Name: "bytes", Type: "INTEGER", NotNull: true},
}

// Schema creates the tables of a buffer with the default table name: the
// outbox table of events, the one-row table of counts and its triggers. [New]
// runs it. For another name use [SchemaFor].
const Schema = outbox.Schema + "\n" + schemaTail

// schemaTail is usageSchema for the default table, as a constant.
const schemaTail = `CREATE TABLE IF NOT EXISTS event_outbox_usage (
    id     INTEGER PRIMARY KEY CHECK (id = 1),
    events INTEGER NOT NULL,
    bytes  INTEGER NOT NULL
) STRICT;
CREATE TRIGGER IF NOT EXISTS event_outbox_usage_insert AFTER INSERT ON event_outbox
WHEN NEW.published_at IS NULL
BEGIN
    UPDATE event_outbox_usage SET events = events + 1, bytes = bytes + length(NEW.payload);
END;
CREATE TRIGGER IF NOT EXISTS event_outbox_usage_published AFTER UPDATE OF published_at ON event_outbox
WHEN OLD.published_at IS NULL AND NEW.published_at IS NOT NULL
BEGIN
    UPDATE event_outbox_usage SET events = events - 1, bytes = bytes - length(OLD.payload);
END;
CREATE TRIGGER IF NOT EXISTS event_outbox_usage_delete AFTER DELETE ON event_outbox
WHEN OLD.published_at IS NULL
BEGIN
    UPDATE event_outbox_usage SET events = events - 1, bytes = bytes - length(OLD.payload);
END;`

// SchemaFor returns [Schema] for the table of events named name. It returns
// an error wrapping [ErrInvalidOption] when name is not a plain SQL
// identifier.
func SchemaFor(name string) (string, error) {
	events, err := outbox.SchemaFor(name)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	return events + "\n" + strings.ReplaceAll(usageSchema, "{t}", name), nil
}

// Verify checks that db has the tables and triggers of [Schema] under the
// default name, or under the name given by [WithTable]; other options are
// ignored. Apps that copy the SQL into their own migrations call it
// afterwards. It returns an error wrapping [sqlitedb.ErrTableMissing] or
// [sqlitedb.ErrSchemaMismatch], or a database error.
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	b := &Buffer{table: DefaultTable}
	for _, o := range opts {
		if o != nil {
			if err := o(b); err != nil {
				return err
			}
		}
	}
	if db == nil {
		return fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	return verify(ctx, db.Read(), b.table)
}

func verify(ctx context.Context, q outbox.Querier, table string) error {
	if err := outbox.Table(table).Verify(ctx, q); err != nil {
		return fmt.Errorf("auditbuffer: verify: %w", err)
	}
	if err := sqlitedb.VerifyTable(ctx, q, table+"_usage", usageColumns); err != nil {
		return fmt.Errorf("auditbuffer: verify: %w", err)
	}
	for _, suffix := range triggers {
		var n int
		err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_schema WHERE type = 'trigger' AND name = ?", table+suffix).Scan(&n)
		if err != nil {
			return fmt.Errorf("auditbuffer: verify: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("auditbuffer: verify: %w: trigger %s%s is missing", sqlitedb.ErrSchemaMismatch, table, suffix)
		}
	}
	return nil
}

// synchronousFull is the value of PRAGMA synchronous for FULL; EXTRA is
// higher.
const synchronousFull = 2

// open checks the database, installs the tables and recovers what an earlier
// process left.
func (b *Buffer) open(ctx context.Context) error {
	var mode int
	if err := b.db.Write().QueryRowContext(ctx, "PRAGMA synchronous").Scan(&mode); err != nil {
		return fmt.Errorf("auditbuffer: read synchronous: %w", err)
	}
	if mode < synchronousFull {
		return fmt.Errorf("%w: synchronous is %d, want FULL (%d)", ErrNotDurable, mode, synchronousFull)
	}
	if err := b.db.QuickCheck(ctx); err != nil {
		return fmt.Errorf("auditbuffer: %w", err)
	}
	var pageSize int64
	if err := b.db.Write().QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return fmt.Errorf("auditbuffer: read page size: %w", err)
	}
	b.maxPages = pageLimit(b.maxEvents, b.maxBytes, pageSize)
	usage, err := SchemaFor(b.table)
	if err != nil {
		return err
	}
	err = b.db.Tx(ctx, "auditbuffer.open", func(tx *sqlitedb.Tx) error {
		// A table with other columns is refused before anything is written.
		if err := sqlitedb.VerifyTable(ctx, tx, b.table+"_usage", usageColumns); err != nil && !isMissing(err) {
			return fmt.Errorf("auditbuffer: %w", err)
		}
		if err := outbox.Table(b.table).Install(ctx, tx); err != nil {
			return fmt.Errorf("auditbuffer: %w", err)
		}
		if _, err := tx.ExecContext(ctx, usage); err != nil {
			return fmt.Errorf("auditbuffer: create tables: %w", err)
		}
		if err := verify(ctx, tx, b.table); err != nil {
			return err
		}
		for _, q := range []string{
			"DELETE FROM {t} WHERE published_at IS NOT NULL",
			// Recount, in case rows were changed without the triggers.
			"INSERT OR REPLACE INTO {t}_usage (id, events, bytes) SELECT 1, COUNT(*), COALESCE(SUM(length(payload)), 0) FROM {t}",
		} {
			if _, err := tx.ExecContext(ctx, b.sql(q)); err != nil {
				return fmt.Errorf("auditbuffer: recover: %w", err)
			}
		}
		_, err := tx.ExecContext(ctx, b.sql("UPDATE {t} SET next_attempt_at = ? WHERE published_at IS NULL AND dead_at IS NULL"),
			sqlitedb.Millis(b.clk.Now()))
		if err != nil {
			return fmt.Errorf("auditbuffer: recover: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("auditbuffer: open: %w", err)
	}
	return nil
}

func isMissing(err error) bool { return errors.Is(err, sqlitedb.ErrTableMissing) }

// sql replaces {t} in a query with the table name, a checked identifier.
func (b *Buffer) sql(q string) string { return strings.ReplaceAll(q, "{t}", b.table) }

// pageLimit is the size the database may grow to, in pages: well above what
// the limits allow, so that it only matters when the counting is wrong.
func pageLimit(events, bytes, pageSize int64) int64 {
	const slack, perEvent, maxPages = 32 << 20, 1024, math.MaxInt32
	size := float64(slack) + 2*float64(bytes) + float64(events)*perEvent
	return int64(min(size/float64(max(pageSize, 512)), maxPages))
}
