package sqlmigrate

import (
	"errors"
	"strings"
)

var (
	// ErrInvalid reports migrations or options that cannot be used: a
	// bad file name, a version that is not positive or is used twice, a
	// migration with neither or both of SQL and Func, or a bad table name.
	// Load and New return it.
	ErrInvalid = errors.New("sqlmigrate: invalid migrations")

	// ErrSchema reports a migrations table that exists with other columns
	// than Schema describes: the table of another tool (golang-migrate's
	// schema_migrations), or this module's own table from before
	// milliseconds and STRICT. Install, Verify, Status and Up return it. Use
	// WithTable to pick another name, or adopt the old table with
	// ImportLegacy.
	ErrSchema = errors.New("sqlmigrate: migrations table has other columns than expected")

	// ErrTooNew reports a database that has a migration applied whose
	// version is higher than every known migration: it was migrated by a
	// newer release. Running an older binary against it is refused; run
	// the newer release or restore a backup. Migrator.Up returns it.
	ErrTooNew = errors.New("sqlmigrate: database schema is newer than the known migrations")

	// ErrUnknown reports a database with an applied migration that is not
	// among the known ones but is lower than the latest: a migration was
	// deleted or renumbered after it ran. Migrator.Up returns it.
	ErrUnknown = errors.New("sqlmigrate: database has applied migrations that are not known")

	// ErrChecksum reports an applied SQL migration whose text changed
	// since it ran. Revert the edit and add a new migration instead, or
	// repair the recorded checksum (see Checksum). Migrator.Up returns it
	// unless checksums are turned off with WithChecksums(false).
	ErrChecksum = errors.New("sqlmigrate: applied migration was changed")

	// ErrOutOfOrder reports a pending migration whose version is lower
	// than the newest applied one, typically from branches merged out of
	// number order. Migrations only run in version order, so it is refused
	// instead of skipped; renumber it above the current version.
	// Migrator.Up returns it.
	ErrOutOfOrder = errors.New("sqlmigrate: pending migration is older than the database schema")
)

// MigrationError reports a migration that failed to apply: its SQL or Func
// failed, the WithAfterEach check failed, or its transaction could not
// begin, record the version or commit. The migration's transaction was
// rolled back; the migrations before it stay applied.
type MigrationError struct {
	// Version and Name identify the migration.
	Version int64
	Name    string

	// Err is the underlying error.
	Err error
}

// Error returns "sqlmigrate: migration <version> (<name>): <cause>".
func (e *MigrationError) Error() string {
	return "sqlmigrate: migration " + versionLabel(e.Version, e.Name) + ": " + e.Err.Error()
}

// Unwrap returns the underlying error.
func (e *MigrationError) Unwrap() error { return e.Err }

// labels lists record labels for an error message.
func labels(recs []Record) string {
	parts := make([]string, len(recs))
	for i := range recs {
		parts[i] = versionLabel(recs[i].Version, recs[i].Name)
	}
	return strings.Join(parts, ", ")
}

// migrationLabels lists migration labels for an error message.
func migrationLabels(migs []Migration) string {
	parts := make([]string, len(migs))
	for i := range migs {
		parts[i] = migs[i].label()
	}
	return strings.Join(parts, ", ")
}
