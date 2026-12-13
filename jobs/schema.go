package jobs

import (
	"context"
	"database/sql"
	"fmt"
)

// Schema is the SQL that creates the jobs table and its indexes. It is
// idempotent (every statement is IF NOT EXISTS) and holds several statements
// separated by semicolons: run it with Install, or put it in a migration. The
// table name is fixed.
//
// Columns: id (text primary key), kind, payload (blob), state (queued,
// running, succeeded or failed), attempts and max_attempts, run_at (when the
// job is next due), lease_until (set while running), dedup_key,
// correlation_id, last_error, and created_at and updated_at. Every time is
// an INTEGER of Unix microseconds in UTC.
const Schema = `CREATE TABLE IF NOT EXISTS jobs (
    id             TEXT    NOT NULL PRIMARY KEY,
    kind           TEXT    NOT NULL,
    payload        BLOB    NOT NULL,
    state          TEXT    NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed')),
    attempts       INTEGER NOT NULL DEFAULT 0,
    max_attempts   INTEGER NOT NULL,
    run_at         INTEGER NOT NULL,
    lease_until    INTEGER,
    dedup_key      TEXT,
    correlation_id TEXT    NOT NULL DEFAULT '',
    last_error     TEXT    NOT NULL DEFAULT '',
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS jobs_due ON jobs (state, run_at);
CREATE UNIQUE INDEX IF NOT EXISTS jobs_dedup ON jobs (kind, dedup_key)
    WHERE dedup_key IS NOT NULL AND state IN ('queued', 'running');
`

// Install creates the jobs table and indexes in db by running Schema. It is
// safe to call on every start. It returns the database's error, wrapped.
func Install(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("jobs: install: %w", ErrInvalidOption)
	}
	if _, err := db.ExecContext(ctx, Schema); err != nil {
		return fmt.Errorf("jobs: install schema: %w", err)
	}
	return nil
}
