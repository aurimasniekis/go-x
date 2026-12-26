# storage

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/storage.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/storage)

Storage usage and cleanup by category: SQLite tables, files and audit events, with a preview before anything is removed.

## Install

```sh
go get github.com/aurimasniekis/go-x/storage@latest
```

## Usage

```go
s, err := storage.New(db, dataDir, []storage.Category{
    {
        ID: "jobs", Title: "Finished jobs", MinAge: 7 * 24 * time.Hour,
        Source: storage.Table{
            Name: "jobs", TimeColumn: "finished_at", SizeColumns: []string{"payload", "result"},
            Where: "state IN ('done', 'failed')", // constant SQL, never input
        },
    },
    {ID: "logs", Title: "Logs", Source: storage.Files("logs", ".log")},
    {
        ID: "audit", Title: "Audit log", MinAge: 90 * 24 * time.Hour,
        Source: storage.Pruned(storage.Table{
            Name: "audit_events", TimeColumn: "at", SizeColumns: []string{"details"},
        }, auditStore), // an *auditchain.Store
    },
})

list, err := s.List(ctx) // count, bytes and oldest of every category

preview, err := s.Cleanup(ctx, "jobs", 30*24*time.Hour, true) // dry run
// ... show preview.Count and preview.Bytes, keep preview.Before ...
done, err := s.CleanupBefore(ctx, "jobs", preview.Before, false) // removes what was shown
```

An age of zero or less, or below the category's `MinAge`, returns
`ErrTooRecent`; an unknown category returns `ErrUnknownCategory`. Bytes are
content bytes, an estimate: SQLite reuses freed space instead of shrinking the
file (see [sqlitedb](../sqlitedb)'s `IncrementalVacuum`). The module has no
tables of its own.

## Keep the newest files

A cleanup by age can remove every file of a directory: when no backup was made
for a month, removing backups older than a week leaves none. Keeping is off by
default, so turn it on wherever the newest files matter:

```go
{ID: "backups", Title: "Backups", Source: storage.Files("backups", ".db").KeepNewest(3)},
```

The three newest files stay, however old they are, in the preview too. Table,
audit log and custom sources have no such option. See
[keeping the newest files](docs/cleanup.md).

## Guides

- [Sources](docs/sources.md): tables, files, the audit log and your own.
- [Previewing and cleaning up](docs/cleanup.md): confirmation, errors, failures and disk space.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
