package sqlmigrate

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// DefaultGooseTable is the name of goose's history table, read by
// ImportGoose unless another is given.
const DefaultGooseTable = "goose_db_version"

// ImportGoose adopts the history of a database that goose migrated, once,
// so Up does not run the migrations again. It reads gooseTable
// (DefaultGooseTable when empty; the same identifier rules as WithTable),
// takes the versions whose latest row says they are applied (goose records a
// rollback as a new row with is_applied false; version 0, goose's own
// bookkeeping row, is ignored) and records each in the Migrator's table with
// the name of the known migration, an empty checksum (so the text is not
// compared) and the current time.
//
// The migrations table is created when missing and every insert happens in
// one transaction. ImportGoose is idempotent: versions already recorded are
// left as they are, so it is safe to call at every start; it returns how
// many it added. Versions that goose applied and the Migrator does not know
// are imported too, so the next Up reports them (ErrTooNew or ErrUnknown)
// instead of hiding them.
//
// ImportGoose returns the read error when gooseTable does not exist, so
// call it only on a database that has one; on SQLite check sqlite_master
// first (see the adopting guide). goose_db_version is not changed or dropped.
func (m *Migrator) ImportGoose(ctx context.Context, db DB, gooseTable string) (int, error) {
	if gooseTable == "" {
		gooseTable = DefaultGooseTable
	}
	if !validTable(gooseTable) {
		return 0, fmt.Errorf("%w: goose table name %q", ErrInvalid, gooseTable)
	}
	if _, err := db.ExecContext(ctx, m.createSQL); err != nil {
		return 0, fmt.Errorf("sqlmigrate: create migrations table: %w", err)
	}
	have, err := m.read(ctx, db)
	if err != nil {
		return 0, err
	}
	had := make(map[int64]bool, len(have))
	for _, r := range have {
		had[r.Version] = true
	}
	versions, err := readGoose(ctx, db, gooseTable)
	if err != nil {
		return 0, err
	}
	names := make(map[int64]string, len(m.migrations))
	for i := range m.migrations {
		names[m.migrations[i].Version] = m.migrations[i].Name
	}
	var todo []int64
	for _, v := range versions {
		if !had[v] {
			todo = append(todo, v)
		}
	}
	if len(todo) == 0 {
		return 0, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("sqlmigrate: import goose history: begin: %w", err)
	}
	at := m.now().UTC().Truncate(time.Microsecond).UnixMicro()
	for _, v := range todo {
		if _, err := tx.ExecContext(ctx, m.insertSQL, v, names[v], "", at); err != nil {
			_ = tx.Rollback()
			return 0, fmt.Errorf("sqlmigrate: import goose version %d: %w", v, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("sqlmigrate: import goose history: commit: %w", err)
	}
	return len(todo), nil
}

// readGoose returns the applied versions in a goose history table, ascending.
func readGoose(ctx context.Context, db DB, table string) ([]int64, error) {
	rows, err := db.QueryContext(ctx, "SELECT version_id, is_applied FROM "+table+" ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("sqlmigrate: read goose history %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	state := map[int64]bool{}
	for rows.Next() {
		var (
			v       int64
			applied bool
		)
		if err := rows.Scan(&v, &applied); err != nil {
			return nil, fmt.Errorf("sqlmigrate: read goose history %s: %w", table, err)
		}
		state[v] = applied // later rows win
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlmigrate: read goose history %s: %w", table, err)
	}
	var out []int64
	for v, ok := range state {
		if ok && v > 0 {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out, nil
}
