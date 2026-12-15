// Package sqlmigrate applies forward-only SQL schema migrations through
// database/sql, with any driver.
//
// Migrations are numbered SQL files, usually embedded with embed.FS and read
// with Load, Go functions (Migration.Func), or both. New validates them and
// returns a Migrator; Migrator.Up applies the pending ones in version order,
// each in its own transaction together with the row that records it in the
// migrations table (DefaultTable unless WithTable names another): a STRICT
// SQLite table with INTEGER columns and applied_at in Unix milliseconds (see
// Schema; Install creates it, Verify checks it, ErrSchema reports a table of
// the same name with other columns).
// Migrator.Status reports the state of a database without changing its
// schema.
//
// Up refuses to run, before applying anything, against a database that:
//
//   - has a version applied that is newer than every known migration
//     (ErrTooNew: an older binary against a newer schema);
//   - has an applied version that is not known (ErrUnknown: a migration was
//     deleted or renumbered);
//   - has an applied SQL migration whose text changed since it ran
//     (ErrChecksum; turn off with WithChecksums(false));
//   - would need a pending migration below its current version
//     (ErrOutOfOrder: branches merged out of number order).
//
// A migration marked NoTransaction (a "-- +goose NO TRANSACTION" or
// "-- +sqlmigrate NO TRANSACTION" line in the file) runs outside a
// transaction, for statements such as VACUUM; its version is recorded only
// after it succeeded, and it is not atomic. Migrator.ImportGoose adopts a
// database that goose migrated, Migrator.ImportLegacy one whose applied
// versions sit in any other (version, name, applied_at) table, and WithSnapshots takes a snapshot before
// each Up and keeps the newest N.
//
// A failed migration is rolled back and reported as a *MigrationError; the
// ones before it stay applied. There are no down migrations: fix forward
// with a new migration, or restore a backup taken in the WithBeforeApply
// hook.
//
// A Migrator is immutable and safe for concurrent use. It does not lock the
// database: run Up from one process at a time, or hold a lock around it.
// Without a WithLogger option it logs nothing.
package sqlmigrate
