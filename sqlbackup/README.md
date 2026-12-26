# sqlbackup

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/sqlbackup.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/sqlbackup)

Backup and restore for SQLite apps: online backups with a manifest, verification, offline restore bundles, pre-migration backups and pruning.

- **Online backup:** a consistent copy of a database in use
  ([sqlitedb](../sqlitedb) `Snapshot`, or any type with that method), with a
  JSON manifest: format version, creation time, schema version, size,
  SHA-256 and your own metadata.
- **Verify:** size, checksum, schema version and `PRAGMA integrity_check`
  (or `quick_check`).
- **Restore:** one archive with the backup and extra files, restored into a
  stopped app's data directory with atomic renames, keeping what it replaces.
- **Upkeep:** a hook that backs up before migrations run, retention by count
  and age, and removal of the staging directories that crashed runs left.

## Install

```sh
go get github.com/aurimasniekis/go-x/sqlbackup@latest
go get modernc.org/sqlite@latest # or another database/sql SQLite driver
```

## Usage

```go
import (
    _ "modernc.org/sqlite" // registers the "sqlite" driver

    "github.com/aurimasniekis/go-x/sqlbackup"
)

m, err := sqlbackup.New()
if err != nil {
    return err
}

// While the app runs: db is a *sqlitedb.DB.
b, err := m.CreateIn(ctx, db, "backups", "nightly", map[string]string{"app": version})
if err != nil {
    return err
}
if _, err := m.Verify(ctx, b.Path); err != nil {
    return err
}
_, err = m.Prune(ctx, "backups", sqlbackup.Retention{Prefix: "nightly", KeepLast: 7})

// Move it elsewhere as one file.
_, err = m.Bundle(ctx, b.Path, "app.bundle",
    sqlbackup.File{Name: "config.toml", Path: "data/config.toml"})

// With the app stopped.
res, err := m.RestoreBundle(ctx, "app.bundle", "data/app.db")
if errors.Is(err, sqlbackup.ErrLive) {
    return errors.New("stop the app first")
}
fmt.Println("the replaced database is at", res.SafetyCopy)
```

Checksums detect damage, not tampering, and bundles are not encrypted:
restore only what comes from a place you trust, and protect bundles that hold
secrets.

## Guides

- [Backups](docs/backups.md): take, verify and prune backups, also before
  migrations.
- [Restoring](docs/restoring.md): bundles, what a restore does to the data
  directory and how to undo one.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
