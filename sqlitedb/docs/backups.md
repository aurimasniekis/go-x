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
