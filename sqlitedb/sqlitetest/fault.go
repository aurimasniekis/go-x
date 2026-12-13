package sqlitetest

import (
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// busyError is the error [Busy] returns: SQLITE_BUSY as drivers report it.
type busyError struct{}

func (busyError) Error() string { return "database is locked (injected by sqlitetest)" }

// Code returns SQLITE_BUSY, which is how [sqlitedb.IsBusy] recognizes it.
func (busyError) Code() int { return 5 }

// Busy returns an error for which [sqlitedb.IsBusy] is true. Return it from a
// [CommitFault] function to make a commit fail as a busy writer would, so
// that the transaction is retried.
func Busy() error { return busyError{} }

// CommitFault runs fn just before each commit of a transaction, with the
// transaction's name; a non-nil error fails that attempt as if COMMIT had
// returned it. Return [Busy] to simulate a busy writer (the transaction is
// retried up to [sqlitedb.WithMaxAttempts] times), or any other error to
// fail the transaction. fn must be safe for concurrent use.
func CommitFault(fn func(name string) error) Option {
	return func(c *config) { c.opts = append(c.opts, sqlitedb.WithCommitFault(fn)) }
}

// BusyRetry runs fn after an attempt failed with SQLITE_BUSY and was rolled
// back, before it is retried; attempt is the number of the failed attempt.
// Tests use it to change what the next attempt sees, for example to stop
// injecting a [CommitFault]. fn must be safe for concurrent use.
func BusyRetry(fn func(name string, attempt int, err error)) Option {
	return func(c *config) { c.opts = append(c.opts, sqlitedb.WithBusyRetry(fn)) }
}

// ReadObserver reports the SQL text of every statement a read transaction
// runs, before it runs; see [sqlitedb.WithReadObserver]. Tests use it to check
// which reads a code path does.
func ReadObserver(fn func(query string)) Option {
	return func(c *config) { c.opts = append(c.opts, sqlitedb.WithReadObserver(fn)) }
}
