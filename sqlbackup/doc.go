// Package sqlbackup backs up and restores the SQLite database of an
// application: online copies with a manifest, verification, offline restore
// bundles, backups before migrations and pruning.
//
// A [Manager] does everything. [New] builds one, and its zero value works
// with the defaults.
//
//   - [Manager.Create] and [Manager.CreateIn] copy a database that is in use
//     (through a [Source], normally *sqlitedb.DB) and write a [Manifest]
//     next to the copy.
//   - [Manager.Verify] checks a backup against its manifest and runs SQLite's
//     integrity check on it.
//   - [Manager.Bundle] packs a backup, its manifest and extra files into one
//     archive.
//   - [Manager.RestoreBundle] and [Manager.RestoreBackup] put a backup in
//     place of the database of a stopped application, keeping the replaced
//     files as safety copies.
//   - [Manager.BeforeMigrate] is a hook that takes a backup before
//     migrations run; [Manager.List] and [Manager.Prune] apply a [Retention]
//     policy.
//
// The package reads backups through database/sql with a SQLite driver the
// caller registers (by default the "sqlite" name of modernc.org/sqlite; see
// [WithDriver]). The driver must accept "file:" URIs.
//
// A crash can leave a staging directory behind. [Manager.CreateIn],
// [Manager.Prune], [Manager.Bundle] and the restores remove old ones from the
// directory they work in; a lock keeps those still in use (see
// [Manager.CreateIn]).
//
// Checksums detect damage, not tampering: a manifest is not signed, so
// restore only backups and bundles from a place you trust. Bundles are not
// encrypted.
//
// # Concurrency
//
// A [Manager] is immutable and safe for concurrent use. Restores of the same
// database must not run at the same time; on Unix the lock file makes the
// second one fail with [ErrLive].
package sqlbackup
