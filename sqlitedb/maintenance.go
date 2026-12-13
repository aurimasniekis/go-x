package sqlitedb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Health returns the storage health tracker of db. The DB feeds it with the
// result of every write transaction ([DB.Tx]) and of [DB.Checkpoint],
// [DB.IncrementalVacuum] and the integrity checks; its space probe is
// [DB.ProbeSpace]. Read transactions are not observed, so reads that succeed
// never hide a busy writer. The tracker belongs to db: do not share it.
func (db *DB) Health() *Health { return db.health }

// WriterQueue returns how many write transaction attempts are waiting for the
// writer connection or its lock right now, the number to export as a gauge.
// It counts attempts from [DB.Tx], not statements run directly on [DB.Write].
func (db *DB) WriterQueue() int { return int(db.queued.Load()) }

// ProbeSpace commits a write transaction that allocates 64 KiB of new pages
// and frees them again, named "sqlitedb.space_probe". It succeeds only when
// the database file can grow, so it is the evidence that a full disk has
// space again. It creates and drops a temporary-named table inside that one
// transaction, so nothing remains in the schema. It returns the error of the
// transaction; [DB.Health] uses it as its probe.
func (db *DB) ProbeSpace(ctx context.Context) error {
	return db.Tx(ctx, "sqlitedb.space_probe", func(tx *Tx) error {
		for _, q := range []string{
			"CREATE TABLE sqlitedb_space_probe (data BLOB)",
			"INSERT INTO sqlitedb_space_probe (data) VALUES (zeroblob(65536))",
			"DROP TABLE sqlitedb_space_probe",
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
}

// QuickCheck runs PRAGMA quick_check on a reader and returns an error
// wrapping [ErrCorrupt] with the first problems it reports. Failures to run
// the check are returned as they are. A corrupt result marks [DB.Health]
// failed.
func (db *DB) QuickCheck(ctx context.Context) error {
	return db.check(ctx, "quick_check")
}

// IntegrityCheck runs the full, slower PRAGMA integrity_check on a reader
// and returns what [DB.QuickCheck] returns.
func (db *DB) IntegrityCheck(ctx context.Context) error {
	return db.check(ctx, "integrity_check")
}

func (db *DB) check(ctx context.Context, pragma string) error {
	err := checkPragma(ctx, db.read, pragma)
	if err != nil {
		db.health.Observe(err)
	}
	return err
}

func checkPragma(ctx context.Context, d *sql.DB, pragma string) error {
	rows, err := d.QueryContext(ctx, "PRAGMA "+pragma)
	if err != nil {
		return fmt.Errorf("sqlitedb: %s: %w", pragma, err)
	}
	defer func() { _ = rows.Close() }()
	var msgs []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return fmt.Errorf("sqlitedb: %s: %w", pragma, err)
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("sqlitedb: %s: %w", pragma, err)
	}
	if len(msgs) == 1 && msgs[0] == "ok" {
		return nil
	}
	if len(msgs) > 5 {
		msgs = append(msgs[:5], "…")
	}
	return fmt.Errorf("%w: %s reported: %s", ErrCorrupt, pragma, strings.Join(msgs, "; "))
}

// synchronousLevel returns the numeric value PRAGMA synchronous reports.
func synchronousLevel(s Synchronous) string {
	switch s {
	case SynchronousOff:
		return "0"
	case SynchronousNormal:
		return "1"
	case SynchronousFull:
		return "2"
	default:
		return "3"
	}
}

// VerifyPragmas checks out the writer connection and every reader connection
// at once and verifies that each has the settings [Open] configured: WAL
// journal mode, the synchronous level, foreign_keys on, trusted_schema off,
// the busy timeout, and query_only on readers only. It returns an error
// wrapping [ErrPragma] naming the first difference, or the driver error. It
// waits for transactions that hold a connection, until ctx ends, so call it
// from a health check or at startup rather than under load.
func (db *DB) VerifyPragmas(ctx context.Context) error {
	if err := db.verifyPool(ctx, db.write, "writer", 1, false); err != nil {
		return err
	}
	return db.verifyPool(ctx, db.read, "reader", db.cfg.readers, true)
}

func (db *DB) verifyPool(ctx context.Context, pool *sql.DB, kind string, n int, readOnly bool) error {
	conns := make([]*sql.Conn, 0, n)
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for range n {
		c, err := pool.Conn(ctx)
		if err != nil {
			return fmt.Errorf("sqlitedb: verify pragmas: %s connection: %w", kind, err)
		}
		conns = append(conns, c)
	}
	want := map[string]string{
		"journal_mode":   "wal",
		"synchronous":    synchronousLevel(db.cfg.synchronous),
		"foreign_keys":   "1",
		"trusted_schema": "0",
		"busy_timeout":   strconv.FormatInt(db.cfg.busyTimeout.Milliseconds(), 10),
		"query_only":     map[bool]string{true: "1", false: "0"}[readOnly],
	}
	for i, c := range conns {
		for _, name := range []string{"journal_mode", "synchronous", "foreign_keys", "trusted_schema", "busy_timeout", "query_only"} {
			var got string
			if err := c.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got); err != nil {
				return fmt.Errorf("sqlitedb: verify pragmas: %s %d: pragma %s: %w", kind, i, name, err)
			}
			if !strings.EqualFold(got, want[name]) {
				return fmt.Errorf("%w: %s connection %d: PRAGMA %s = %s, want %s", ErrPragma, kind, i, name, got, want[name])
			}
		}
	}
	return nil
}

// CheckpointMode is the mode of a WAL checkpoint, see
// https://sqlite.org/pragma.html#pragma_wal_checkpoint.
type CheckpointMode string

// Checkpoint modes.
const (
	// CheckpointPassive checkpoints what it can without waiting for readers
	// or writers.
	CheckpointPassive CheckpointMode = "PASSIVE"
	// CheckpointFull waits for writers and readers, then checkpoints the
	// whole WAL.
	CheckpointFull CheckpointMode = "FULL"
	// CheckpointRestart is FULL, and also waits until readers use the
	// database file so the next write restarts the WAL.
	CheckpointRestart CheckpointMode = "RESTART"
	// CheckpointTruncate is RESTART, and also truncates the WAL file to zero
	// bytes.
	CheckpointTruncate CheckpointMode = "TRUNCATE"
)

// CheckpointResult is what PRAGMA wal_checkpoint reports.
type CheckpointResult struct {
	// Busy is true when the checkpoint could not complete because another
	// connection held a lock.
	Busy bool
	// LogFrames is the number of frames in the WAL.
	LogFrames int
	// Checkpointed is the number of frames moved into the database file.
	Checkpointed int
}

// Checkpoint runs a WAL checkpoint on the writer connection. It returns
// [ErrInvalidOption] for an unknown mode, and a driver error otherwise. A
// checkpoint that could not finish is reported through
// [CheckpointResult.Busy], not as an error. The outcome feeds [DB.Health].
func (db *DB) Checkpoint(ctx context.Context, mode CheckpointMode) (CheckpointResult, error) {
	switch mode {
	case CheckpointPassive, CheckpointFull, CheckpointRestart, CheckpointTruncate:
	default:
		return CheckpointResult{}, fmt.Errorf("%w: checkpoint mode %q", ErrInvalidOption, mode)
	}
	var busy int
	var res CheckpointResult
	err := db.write.QueryRowContext(ctx, "PRAGMA wal_checkpoint("+string(mode)+")").Scan(&busy, &res.LogFrames, &res.Checkpointed)
	res.Busy = busy != 0
	if err != nil {
		err = fmt.Errorf("sqlitedb: checkpoint: %w", err)
	}
	db.health.Observe(err)
	return res, err
}

// IncrementalVacuum returns up to pages free pages to the file system on the
// writer connection; zero or a negative value returns all of them. It only
// has an effect on databases created with incremental auto-vacuum
// ([WithAutoVacuum], the default). The outcome feeds [DB.Health].
func (db *DB) IncrementalVacuum(ctx context.Context, pages int) error {
	_, err := db.write.ExecContext(ctx, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", max(pages, 0)))
	if err != nil {
		err = fmt.Errorf("sqlitedb: incremental vacuum: %w", err)
	}
	db.health.Observe(err)
	return err
}

// Sizes returns the size in bytes of the database file and of its -wal file.
// A file that does not exist or cannot be read counts as zero.
func (db *DB) Sizes() (dbBytes, walBytes int64) {
	if fi, err := os.Stat(db.path); err == nil {
		dbBytes = fi.Size()
	}
	if fi, err := os.Stat(db.path + "-wal"); err == nil {
		walBytes = fi.Size()
	}
	return dbBytes, walBytes
}
