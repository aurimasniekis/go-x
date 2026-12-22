package sqlbackup

import "errors"

// Errors returned by this package. They are wrapped with details; test with
// errors.Is.
var (
	// ErrInvalidOption reports an option, retention policy, name or path
	// that cannot be used.
	ErrInvalidOption = errors.New("sqlbackup: invalid option")
	// ErrExists reports that the file to be written already exists.
	// Nothing is overwritten.
	ErrExists = errors.New("sqlbackup: file already exists")
	// ErrManifest reports a manifest that is missing, unreadable, malformed
	// or written in a format version this package does not know.
	ErrManifest = errors.New("sqlbackup: invalid manifest")
	// ErrMismatch reports a file that differs from what its manifest says:
	// size, checksum or schema version.
	ErrMismatch = errors.New("sqlbackup: backup does not match its manifest")
	// ErrIntegrity reports a database that fails SQLite's integrity check
	// or is not a database. Errors that wrap it also wrap
	// sqlitedb.ErrCorrupt.
	ErrIntegrity = errors.New("sqlbackup: database failed the integrity check")
	// ErrBundle reports a bundle that is damaged or not a bundle.
	ErrBundle = errors.New("sqlbackup: invalid bundle")
	// ErrLive reports that the database to be replaced is in use.
	ErrLive = errors.New("sqlbackup: database is in use")
)
