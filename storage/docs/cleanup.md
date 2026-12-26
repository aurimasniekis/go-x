---
title: Previewing and cleaning up
weight: 20
summary: "Show what a cleanup would remove, confirm it, handle errors and partial failures, and get disk space back."
---

## Preview, then confirm

```go
preview, err := s.Cleanup(ctx, id, olderThan, true)
// later, when the person confirms:
done, err := s.CleanupBefore(ctx, id, preview.Before, false)
```

Confirm with `CleanupBefore`, not `Cleanup`: an age is measured from now, so
repeating it an hour later would also remove an hour of data that was never
shown. (A file source with `KeepNewest` has one exception, described below.)
The cutoff has millisecond precision and survives a round trip through
JSON.

## Keeping the newest files

An age cleanup removes everything older than the cutoff, even if nothing newer
exists. When backups stop being made, the next cleanup can remove the last ones
you have. `MinAge` does not prevent this. For a file source, say how many of
the newest files to keep:

```go
storage.Files("backups", ".db").KeepNewest(1)
```

- The default, 0, keeps none; a negative number makes `New` fail.
- The newest are picked from all matching files, including ones newer than the
  cutoff, so one recent backup lets all older ones go.
- Newest means the latest modification time. Of files with the same time, the
  name that sorts last is kept first. Copying files without preserving their
  times changes which ones count as newest.
- Contents are not checked: an empty or half-written file with the suffix
  counts like any other.
- A preview and its confirmation remove the same files while the directory does
  not change. The newest are picked again at confirmation: if a new file
  arrived in between, a file that the preview kept can be removed too, and if a
  kept file disappeared, the next newest is kept instead.
- `List` still counts the kept files, and `Result` does not.

Only file sources have this. A table or your own `Source` can be emptied by an
age cleanup; protect what must stay with `Table.Where` or in your source.

## Errors

| Error | When | apperr code (HTTP) |
| ----- | ---- | ------------------ |
| `ErrUnknownCategory` | no category has the ID | `CodeNotFound` (404) |
| `ErrTooRecent` | age of zero or less, or below `MinAge`; a cutoff that is not in the past | `CodeInvalid` (422) |
| `ErrInvalidOption` | `New` got an invalid category, source or option | `CodeInvalid` (422) |

Other errors come from the database, the file system or your source, wrapped.

## Failures midway

A cleanup is not one transaction. Tables are deleted in batches and files one
by one, and it stops at the first failure. The `Result` returned with the error
counts what is already gone; running the cleanup again with the same cutoff
removes the rest. A file that something else removed in the meantime is not an
error. For a `Pruned` source the bytes of a partial cleanup are worked out from
a second preview, and are 0 when that fails too.

## Bytes and disk space

`Bytes` adds up content: the size columns of a table or the sizes of files. It
leaves out indexes and page overhead. Deleting rows does not shrink the
database file, because SQLite reuses the space. To return free pages to the
file system, call `db.IncrementalVacuum(ctx, 0)` after a cleanup (see
[sqlitedb](../../sqlitedb)).

`List` reads every row and file of every category. Call it when somebody opens
the page, not on every request.
