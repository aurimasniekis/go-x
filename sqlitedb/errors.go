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
	// ErrCorrupt is returned (wrapped) by [DB.QuickCheck] and
	// [DB.IntegrityCheck] when the check reports problems. [IsCorrupt]
	// reports true for it.
	ErrCorrupt = errors.New("sqlitedb: database is corrupt")
	// ErrPragma is returned (wrapped) by [DB.VerifyPragmas] when a
	// connection does not have the expected settings.
	ErrPragma = errors.New("sqlitedb: unexpected pragma value")
)

// SQLite primary result codes, see https://sqlite.org/rescode.html.
const (
	codeBusy       = 5
	codeLocked     = 6
	codeReadonly   = 8
	codeIOErr      = 10
	codeCorrupt    = 11
	codeFull       = 13
	codeCantOpen   = 14
	codeNotADB     = 26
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

// IsFull reports whether err, or an error it wraps, is SQLITE_FULL: the disk
// or the database file cannot grow. It detects the code the same way as
// [IsBusy].
func IsFull(err error) bool {
	if c, ok := resultCode(err); ok {
		return c == codeFull
	}
	return hasMessage(err, "database or disk is full", "sqlite_full")
}

// IsIO reports whether err, or an error it wraps, is a storage I/O failure:
// SQLITE_IOERR, SQLITE_CANTOPEN or SQLITE_READONLY (a read-only or vanished
// file, for example after the disk went read-only). It detects the code the
// same way as [IsBusy]. Note that a statement that writes through
// [DB.Read], which is query_only, also fails with SQLITE_READONLY.
func IsIO(err error) bool {
	if c, ok := resultCode(err); ok {
		return c == codeIOErr || c == codeCantOpen || c == codeReadonly
	}
	return hasMessage(err, "disk i/o error", "unable to open database file", "readonly database",
		"sqlite_ioerr", "sqlite_cantopen", "sqlite_readonly")
}

// IsCorrupt reports whether err, or an error it wraps, means the database
// file is damaged: [ErrCorrupt], SQLITE_CORRUPT or SQLITE_NOTADB. It detects
// the code the same way as [IsBusy].
func IsCorrupt(err error) bool {
	if errors.Is(err, ErrCorrupt) {
		return true
	}
	if c, ok := resultCode(err); ok {
		return c == codeCorrupt || c == codeNotADB
	}
	return hasMessage(err, "database disk image is malformed", "file is not a database",
		"sqlite_corrupt", "sqlite_notadb")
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
