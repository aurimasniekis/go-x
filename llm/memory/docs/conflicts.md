---
title: Conflicts and retries
weight: 20
summary: "A stale write is rejected with ErrConflict like a git push: per-file rules, versions, the conflict error, retrying, races and idempotency."
---

`Store.Commit(ctx, scope, base, changes, meta)` applies changes that were made
from revision `base`. Like `git push`, it does not accept a note that changed
since you read it: the write is rejected with `ErrConflict`. Nothing is merged,
nothing is lost and no sibling note is created. Besides conflicts, a commit
fails only on [validation](limits.md).

Each changed path is checked on its own. The commit goes through only when
**none** of the paths it changes has moved; then the head moves by
compare-and-swap.

For every changed path, with **B** the version the change was made from (the
file at the base revision, or `Change.Base`), **H** the file at the current
head and **S** the commit's version:

| B vs H | Change | Result |
| --- | --- | --- |
| same version | any | applied |
| H already equals S (or both deleted) | any | accepted, nothing to do |
| H changed or deleted | put or delete | `ErrConflict` |
| B absent, H exists | create | `ErrConflict`: creating an existing note conflicts too |
| H absent, B existed | edit | `ErrConflict`: the note was deleted since |

Paths the commit did not touch keep the head's version. If any path
conflicts, the whole commit is rejected and nothing is written.

## The conflict error

A rejected commit returns an error that satisfies
`errors.Is(err, memory.ErrConflict)`. With `errors.As` it is a
`*memory.ConflictError`:

```go
_, err := store.Commit(ctx, scope, base, changes, meta)
if ce, ok := errors.AsType[*memory.ConflictError](err); ok {
    // ce.Revision: the head the check was made against.
    for _, c := range ce.Conflicts {
        // c.Path:    the rejected path (sorted).
        // c.Version: its current version at ce.Revision: the content hash
        //            (File.Blob), or memory.Absent when it was deleted.
    }
}
```

The error carries versions, never content. To retry: read the current files
(`Collection.ReadFile(ctx, ce.Revision, path)`), redo the change on top of
them, and commit again with `ce.Revision` as the base (or `c.Version` as
`Change.Base`). A conflicting retry is rejected again, so loop until it goes
through. Each rejection means another commit landed, so the loop makes
progress.

```go
for {
    _, err := store.Commit(ctx, scope, base, changes, meta)
    ce, ok := errors.AsType[*memory.ConflictError](err)
    if !ok {
        return err
    }
    base = ce.Revision
    changes = redo(ce) // re-read ce.Conflicts' paths and rebuild the changes
}
```

Sessions have the same flow with `Session.ReadHead` and `Session.Resolve`; see
[sessions](sessions.md). Over [HTTP](remote.md) the error keeps its type and
versions, and the server answers 409.

Two sessions that both append to the end of one note are two writers from the
same base: one wins and the other is rejected, re-reads, appends again and
wins on the retry. With many writers appending to one shared note, expect
rejections and retries, or give each writer its own note. The check and the
head's compare-and-swap give every backend (memory, `Dir`, object store, SQL)
the same guarantee: of any number of writers from one base, exactly one wins.

## Versions

A *version* is a file's content hash: the hex SHA-256 in `File.Blob`, or
`memory.Absent` for a file that does not exist. Equal content has an equal
version, so a writer that rewrites a note to what the head already has is not
in conflict. When the base revision has been removed by maintenance and a
change carries no `Change.Base`, the commit is checked against an empty base
and says so in `Result.Notes`: edits of existing files and deletes conflict
instead of being applied blindly.

Notes named like `stem~name.ext` are ordinary notes. Earlier versions wrote
such files as conflict siblings; they can be read, edited and deleted like any
other note, and nothing treats them specially any more.

## Races and retries

A commit reads the head, checks its changes against it, writes the new
snapshot and revision, and swaps the head from the version it read to the new
one. If another commit won the race (`ErrHeadMoved`), it waits a random time
(up to 2 ms after the first loss, doubling to at most 512 ms, or up to twice
the time one attempt took when that is longer, at most 2 s; it returns early
with the context's error) and checks again against the new head. After
`WithRetries` retries (default 16) it gives up with `ErrBusy`; nothing was
committed, and the commit can be retried.

One collection takes commits one at a time, so its throughput is bounded by
how long one commit takes on the backend: thousands per second in memory,
and tens per second on a `Dir` whose every write is synced to disk. Bursts
of concurrent commits well above that rate (say 32 writers committing as
fast as they can to one `Dir` collection) get some `ErrBusy` results; 12
sessions committing at once, the case the conformance suite runs on every
backend, do not.

## Idempotent commits

A commit with `Meta.Key` set is idempotent. When a revision with that key
already exists between the base and the head, `Commit` returns that earlier
result (`Result.Replayed`) and writes nothing new. Sessions use
`<session ID>/<counter>` keys, so a retry after a crash never applies the
same changes twice.

## Per-path bases

`Change.Base` can name the content a change was made from when that is not
the file at the commit's base revision: the hex SHA-256 of that content, or
`memory.Absent`. Sessions send it with every change: the content they
checked out, or the version of a file that changed while a commit was in
flight. The next commit is then checked against the right version, even when
maintenance has removed the session's base revision.

## What a commit returns

`Result.Revision` is the new head. `Notes` has readable remarks, such as an
ignored change to the generated index or a base revision that was removed. A
commit that changes nothing returns the current head and writes no revision.

## Migrating from merging (before v0.3.0)

Versions before 0.3.0 merged concurrent edits by default and wrote conflict
siblings. Since 0.3.0 a stale write is always rejected:

- Handle `ErrConflict` where you commit: re-read, redo, retry (above).
- `WithRejectStale` is a no-op now; remove it (it will be deprecated and removed later).
- Removed: `Result.Merged`, `Result.Siblings`, `Result.Events`,
  `MergeEvent` and the `Merge*` constants, `MergeRecord`,
  `Revision.Merge`, `Collection.Conflicts`, `Note.Conflict` (a `conflict:`
  frontmatter key is now an ordinary unknown key, kept as written),
  `Limits.MergeSteps` and `DefaultMergeSteps`.
- Notes named `stem~name.ext` are no longer reserved or specially marked.
  Stores that hold old siblings keep them as plain notes.
