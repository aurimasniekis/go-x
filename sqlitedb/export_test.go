package sqlitedb

import (
	"context"
	"time"
)

// SetBeforeCommit installs a fault hook that runs just before COMMIT; a
// non-nil error fails the attempt as if COMMIT had failed with it.
func SetBeforeCommit(db *DB, fn func(name string) error) { db.beforeCommit = fn }

// SetOnRetry installs a hook called before each busy retry.
func SetOnRetry(db *DB, fn func(name string, attempt int, err error)) { db.onRetry = fn }

// SetSleep replaces the backoff sleep.
func SetSleep(db *DB, fn func(ctx context.Context, d time.Duration) error) { db.sleep = fn }

// SetCloseWait replaces the time Close waits for running transactions.
func SetCloseWait(db *DB, d time.Duration) { db.closeWait = d }

// RetryDelay exposes the backoff schedule.
func RetryDelay(attempt int) time.Duration { return retryDelay(attempt) }
