---
title: Restoring
weight: 20
summary: "Restore a bundle or a backup into a stopped app's data directory, and undo it."
---

## Make a bundle

`Manager.Bundle` verifies a backup and packs it into a gzip-compressed tar
archive together with its manifest and any extra files the app needs, such as
configuration or keys:

```go
_, err := m.Bundle(ctx, "backups/nightly-20260102T030000.000Z.db", "app.bundle",
    sqlbackup.File{Name: "config.toml", Path: "data/config.toml"},
    sqlbackup.File{Name: "keys/master", Path: "data/keys/master"})
```

`Name` is where the file goes, relative to the directory of the database.
It cannot be one of the database's own files. Bundles are not encrypted.

## Restore

Stop the app, then:

```go
res, err := m.RestoreBundle(ctx, "app.bundle", "data/app.db")
```

`Manager.RestoreBackup` does the same with a plain backup, for example one
taken before a failed upgrade. The restore:

1. takes the lock `data/app.db.lock`;
2. unpacks into a temporary directory inside `data` and verifies everything,
   after removing [what a crashed restore left](backups.md#leftovers-of-crashed-runs);
3. checks that no connection holds the database, and lets SQLite fold its WAL
   into the file;
4. replaces the extra files, then the database, each with an atomic rename,
   keeping the old file under `<name>.pre-restore-<UTC time>`.

Nothing changes unless steps 1 to 3 succeed. Each file is replaced
atomically, but the set is not: after a crash or a full disk during step 4,
run the restore again. A damaged current database does not stop a restore.

The restored database keeps the file mode of the one it replaces. A symbolic
link at the database path stays a link, and the file it points to is replaced.

## Is the app really stopped?

`ErrLive` is returned when:

- the app holds the lock of `sqlitedb.WithLock` (Unix only), or
- a connection has the database open in WAL mode, or
- a connection is inside a transaction.

An idle connection in another journal mode leaves no trace, and on platforms
without `flock` there is no lock file. Open the database with
`sqlitedb.WithLock` so that the app cannot start during a restore.

## Undo a restore

With the app stopped, move the safety copy back. `Restored.SafetyCopy` is its
path. If a `-wal` or `-journal` file sits next to it, move that too, and
remove any `-wal` and `-shm` of the database being replaced first:

```sh
rm -f data/app.db-wal data/app.db-shm
mv data/app.db.pre-restore-20260102T030405.006Z data/app.db
```

Safety copies are never pruned; delete them once the restored app works.

## Schema versions

A bundle from a newer release restores fine but holds a newer schema.
`Restored.Manifest.SchemaVersion` says which one, and
[sqlmigrate](../../sqlmigrate) refuses to run an older binary against it.
