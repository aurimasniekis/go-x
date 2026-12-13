package sqlitedb

import (
	"errors"
	"strings"
)

// Errors returned by this package. Errors from the driver and from the
// functions passed to [DB.Tx] and [DB.ReadTx] are returned as they are or
// wrapped with %w, so errors.Is and errors.As still reach them.
var (
	// ErrInvalidPath is returned by [Open] for an empty path, ":memory:", a
	// "file:" URI or a path containing '?': sqlitedb needs a plain file that
	// several connections share.
	ErrInvalidPath = errors.New("sqlitedb: invalid database path")
	// ErrInvalidOption is returned by [Open] for an option value outside its
	// allowed set.
	ErrInvalidOption = errors.New("sqlitedb: invalid option")
	// ErrLocked is returned by [Open] with [WithLock] when another process,
	// or another open DB in this process, holds the lock.
	ErrLocked = errors.New("sqlitedb: database is locked by another owner")
	// ErrClosed is returned (wrapped) by [DB.Tx], [DB.ReadTx] and
	// [DB.Snapshot] after [DB.Close] started.
	ErrClosed = errors.New("sqlitedb: database is closed")
	// ErrCloseTimeout is returned (wrapped) by [DB.Close] when transactions
	// were still running after its wait; the lock is then kept until the
	// process exits.
	ErrCloseTimeout = errors.New("sqlitedb: transactions still running at close")
	// ErrNotWAL is returned by [Open] when the database could not be switched
	// to WAL journal mode (for example on a file system without shared
	// memory support).
	ErrNotWAL = errors.New("sqlitedb: journal mode is not WAL")
)

// SQLite primary result codes, see https://sqlite.org/rescode.html.
const (
	codeBusy       = 5
	codeLocked     = 6
	codeConstraint = 19
)

// IsBusy reports whether err, or an error it wraps, is SQLITE_BUSY or
// SQLITE_LOCKED: the database or a table was locked by another connection
// for longer than the busy timeout. It reads the result code from errors with
// a Code() int method (modernc.org/sqlite) and otherwise matches SQLite's
// standard messages, which every driver passes on. Any error in the chain
// with a Code() int method is taken for a SQLite error, so do not wrap
// unrelated coded errors (HTTP statuses, say) around a database call and
// then classify them.
func IsBusy(err error) bool {
	if c, ok := resultCode(err); ok {
		return c == codeBusy || c == codeLocked
	}
	return hasMessage(err, "database is locked", "database table is locked", "sqlite_busy", "sqlite_locked")
}

// IsConstraint reports whether err, or an error it wraps, is
// SQLITE_CONSTRAINT: a UNIQUE, PRIMARY KEY, NOT NULL, CHECK or FOREIGN KEY
// constraint failed. It detects the code the same way as [IsBusy].
func IsConstraint(err error) bool {
	if c, ok := resultCode(err); ok {
		return c == codeConstraint
	}
	return hasMessage(err, "constraint failed", "sqlite_constraint")
}

// resultCode returns the primary SQLite result code of the first error in
// err's tree with a Code() int method.
func resultCode(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	type coder interface {
		error
		Code() int
	}
	c, ok := errors.AsType[coder](err)
	if !ok {
		return 0, false
	}
	return c.Code() & 0xff, true
}

func hasMessage(err error, needles ...string) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, n := range needles {
		if strings.Contains(msg, n) {
			return true
		}
	}
	return false
}
