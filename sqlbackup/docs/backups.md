---
title: Backups
weight: 10
summary: "Take, verify and prune backups of a database in use, also before migrations."
---

## Take a backup

`Manager.Create` writes the copy to a path you choose; `Manager.CreateIn`
names it `<prefix>-<UTC time>.db` in a directory. Both need a `Source`,
which `*sqlitedb.DB` is. The app keeps reading and writing meanwhile.

Next to the copy goes `<copy>.manifest.json`:

```json
{
  "format_version": 1,
  "created_at": 1767323045006,
  "schema_version": 2,
  "size": 16384,
  "sha256": "9f2c...",
  "metadata": {"app": "1.4.0"}
}
```

`created_at` is in Unix milliseconds. `schema_version` is the highest version
in the [sqlmigrate](../../sqlmigrate) table `schema_migrations`
(`WithMigrationsTable` names another), or 0 without one.

The copy appears under its name only once it is complete, and the manifest is
written last, so treat a copy without a manifest as unfinished.

## Leftovers of crashed runs

A backup or bundle is written in a `.partial-<number>` directory, and a restore
works in `.restore-<number>`. A process that is killed leaves it behind, with
up to a whole copy of the database in it. These calls remove old ones:

| Call | Removes | From |
| ---- | ------- | ---- |
| `CreateIn` (also through `BeforeMigrate`), `Prune` | `.partial-*` | the backup directory |
| `Bundle` | `.partial-*` | the directory of the bundle |
| `RestoreBundle`, `RestoreBackup` | `.restore-*` | the data directory |

`Create` removes nothing, as you choose its path: call `Prune` on that
directory, with a zero `Retention` if every backup should stay.

A directory is removed only when both are true:

- nothing in it, the files included, was written for 24 hours;
- its lock is free. Whoever is writing holds an `flock` on the directory, which
  the kernel drops when the process dies. So a backup that takes longer than 24
  hours stays, also when another process is writing it.

Only real directories named like that are touched, never a symbolic link. A
leftover that cannot be removed does not fail the call: it is logged as a
warning (`WithLogger`) and tried again later.

Delete leftovers by hand where the lock is missing: on platforms without
`flock` (Windows) and file systems that refuse it on a directory (NFS) nothing
is removed. Versions of this module before this cleanup take no lock, so only
the 24 hours protect a backup that one of them is still writing.

To use the package without sqlitedb, implement `Source`, for example with
`VACUUM INTO`.

## Verify

`Manager.Verify` checks a backup without changing it. Branch on the error:

| Error | Meaning |
| ----- | ------- |
| `ErrManifest` | The manifest is missing, unreadable or of an unknown format |
| `ErrMismatch` | Size, checksum or schema version differ from the manifest, or the copy was written to |
| `ErrIntegrity` | SQLite finds the database damaged |

`WithQuickCheck` runs `PRAGMA quick_check`, which is faster and skips the
comparison of indexes with their tables.

Verify a backup where you keep it, not only when you make it: `Create` does
not run the integrity check, and disks fail later.

## Before migrations

`Manager.BeforeMigrate` fits `sqlmigrate.WithBeforeApply`:

```go
migrator, err := sqlmigrate.New(migrations, sqlmigrate.WithBeforeApply(
    m.BeforeMigrate(db, "backups", sqlbackup.Retention{KeepLast: 5})))
```

It runs only when migrations are pending. If the backup fails, nothing is
migrated. The files start with `pre-migration-` and record `from_version` and
`to_version`; only they are pruned by the given policy.

`sqlmigrate.WithSnapshots` is the smaller alternative: a bare copy and a
count limit, without a manifest, verification or restore.

## Retention

A `Retention` has `KeepLast`, `MaxAge` and an optional `Prefix`. A backup is
removed only when every limit that is set allows it:

| Policy | Removes |
| ------ | ------- |
| `KeepLast: 7` | All but the newest 7 |
| `MaxAge: 30 days` | Backups older than 30 days |
| Both | Backups older than 30 days, except the newest 7 |
| Neither | Nothing |

The newest backup is never removed, so an app that stopped taking backups does
not age out its last one. `Prune` only touches what `List` reports: copies
with a readable manifest and the recorded size. Damaged and unknown files stay
for you to look at.
