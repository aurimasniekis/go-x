---
title: Sources
weight: 10
summary: "Declare what each category holds: a SQLite table, a directory of files, the audit log or your own Source."
---

A category is an ID, a title, a minimum age and a `Source`. `storage.New`
binds the built-in sources to the database and the directory you give it.
Used without `New`, their methods return `ErrInvalidOption`.

## Tables

```go
storage.Table{
    Name:        "jobs",
    TimeColumn:  "finished_at",               // INTEGER Unix milliseconds
    SizeColumns: []string{"payload", "result"}, // what Bytes adds up
    Where:       "state IN ('done', 'failed')",
}
```

- Table and column names must be plain identifiers.
- `Where` keeps live rows safe. It becomes part of the statements as written,
  so it must be a constant in your program, never built from input.
- A row whose time is 0, negative or `NULL` is never removed.
- `Usage` counts every row of the table, including those `Where` protects, so
  `Oldest` can be older than anything a cleanup removes.
- Choose the time column set when a row becomes removable. With `created_at`,
  a job that finishes between a preview and its confirmation would be removed
  although the preview did not show it; with `finished_at` it is not.
- Deletes run oldest first, 1000 rows per transaction. An index on the time
  column keeps large cleanups fast.
- Rows removed by a foreign key cascade or a trigger are not counted.
- Views and virtual tables are not supported.

## Files

`storage.Files("logs", ".log")` covers the regular files ending in `.log`
directly in `logs`, below the directory given to `New` (`"."` is that
directory). Symbolic links and subdirectories are ignored, age is the
modification time, and a directory that does not exist holds nothing.
Access goes through `os.Root`, so a `logs` that links outside the directory is
an error. The files of the database given to `New` are left alone, whatever
the suffix; other databases in the directory are not, so choose the suffix and
directory with care. An age cleanup can remove every file; to always keep the
newest, use `KeepNewest` (see [cleaning up](cleanup.md)).

## The audit log

A store that must delete its own entries implements `Pruner`. The Store of
[auditchain](../../auditchain) does:

```go
storage.Pruned(storage.Table{
    Name: "audit_events", TimeColumn: "at", SizeColumns: []string{"details"},
}, auditStore)
```

The table is only read, for the usage; `Where` must be empty. Cleanup calls
`PrunePreview` and `Prune`, so their rules apply: the chain is cut as a prefix,
the newest event is kept, and `Prune` appends an event recording the cut.

## Your own source

Anything with `Usage` and `Cleanup` is a `Source`, for example a module that
has its own `Purge` method. Keep to the contract:

- `Cleanup` removes only what is older than `before`.
- A dry run removes nothing and agrees with the cleanup that follows it.
- On a failure midway, return what was removed together with the error.
- Be safe for concurrent use.

`Storage` sets `Result.Before` and `Result.DryRun` itself.
