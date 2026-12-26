---
title: Backups
weight: 30
summary: "Take consistent online snapshots with Snapshot (VACUUM INTO), name and verify them, and restore from one."
---

`DB.Snapshot(ctx, dst)` writes a consistent copy of the live database to
a new file:

```go
name := fmt.Sprintf("app-%s.db", time.Now().UTC().Format("20060102T150405Z"))
if err := db.Snapshot(ctx, filepath.Join(backupDir, name)); err != nil {
    return fmt.Errorf("backup: %w", err)
}
```

- It runs `VACUUM INTO` on a connection of its own, so the writer and the
  readers stay free and writers keep committing while it runs.
- The copy holds every transaction committed before the snapshot started.
  It is compacted (no free pages) and is a single file with no `-wal`.
- It gets the database's file mode (`WithFileMode`); a missing parent
  directory is created.
- `dst` must not exist: an existing file fails with an error wrapping
  `fs.ErrExist`. A snapshot that fails part-way is removed.
- Cancel `ctx` to stop a long snapshot.

Do not copy the database file with `cp` while it is open: the newest
transactions live in the `-wal` file, and a copy taken mid-write can be
torn.

## Keep several backups

`Snapshot` writes one file under the name you give it. For timestamped
names and retention use [sqlbackup](../../sqlbackup), a separate module that
is built on `Snapshot`:

```sh
go get github.com/aurimasniekis/go-x/sqlbackup@latest
```

```go
m, err := sqlbackup.New()
if err != nil {
    return err
}
// db is a *sqlitedb.DB. The file is backups/app-<UTC time>.db.
if _, err := m.CreateIn(ctx, db, "backups", "app", nil); err != nil {
    return err // nothing is pruned
}
if _, err := m.Prune(ctx, "backups", sqlbackup.Retention{Prefix: "app", KeepLast: 7}); err != nil {
    return err
}
```

The copy appears under its name only once it is complete, with a
`.manifest.json` file next to it. `Prune` removes only backups that have a
manifest and the given prefix, so give each database that shares a
directory its own prefix. See the sqlbackup
[backups guide](../../sqlbackup/docs/backups.md) for verification and backups
before migrations.

## Verify a snapshot

Open the copy and run an integrity check before you rely on it:

```go
snap, err := sqlitedb.Open(ctx, path, sqlitedb.WithReaders(1))
if err != nil {
    return err
}
defer snap.Close()
var res string
if err := snap.Read().QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&res); err != nil {
    return err
}
if res != "ok" {
    return fmt.Errorf("snapshot %s is damaged: %s", path, res)
}
```

## Restore

Stop the service so that nothing has the database open, then replace the
file and remove the leftover WAL files of the old database:

```sh
mv app.db app.db.broken
rm -f app.db-wal app.db-shm
cp backups/app-20261213T020000Z.db app.db
chmod 600 app.db
```

The next `Open` switches the restored file to WAL mode again.
