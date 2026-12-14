---
title: Conflicts and concurrent writes
weight: 20
summary: "How a commit is rejected when a file changed since it was read (ErrConflict, like a rejected git push), how to re-read and retry, versions, races and idempotency."
---

Concurrent edits to one note behave like `git push`. You cannot push a note
that changed since you read it: the write is rejected with `ErrConflict`.
Nothing is merged, nothing is lost, and no sibling note is created.

`Store.Commit(ctx, scope, base, changes, meta)` applies changes that were
made from revision `base`. If the head is still `base`, the changes apply as
they are. If another commit has landed in between, each changed path is
checked on its own. The commit goes through only when **none** of the paths
it changes has moved. Then the head moves by compare-and-swap. Besides
conflicts, a commit fails only on [validation](limits.md).

## What conflicts

For every changed path, with **B** the version the change was made from
(the file at the base revision, or `Change.Base`), **H** the file at the
current head and **S** the commit's version:

| B vs H | Change | Result |
| --- | --- | --- |
| same version | any | applied |
| H already equals S (or both deleted) | any | accepted, nothing to do |
| H changed or deleted | put or delete | `ErrConflict` |
| B absent, H exists | create | `ErrConflict`: creating an existing note conflicts too |
| H absent, B existed | edit | `ErrConflict`: the note was deleted since |

Paths the commit did not touch keep the head's version, whatever happened to
them meanwhile. If any path conflicts, the whole commit is rejected and
nothing is written, so a commit applies completely or not at all.

## The conflict error

A rejected commit returns an error that satisfies `errors.Is(err,
memory.ErrConflict)`. With `errors.As` it is a `*memory.ConflictError`:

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
`Change.Base`). A conflicting retry is rejected again, so loop until it
goes through. Each rejection means another commit landed, so the loop
makes progress.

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

Two sessions that both append to the end of one note are two writers from
the same base: one wins and the other is rejected, re-reads, appends again
and wins on the retry. With many writers on one shared note, expect retries,
or give each writer its own note.

## Versions

A *version* is a file's content hash: the hex SHA-256 in `File.Blob`, or
`memory.Absent` for a file that does not exist. Equal content has an equal
version, so a writer that rewrites a note to what the head already has is
not in conflict.

`Change.Base` names the version a change was made from when that is not the
file at the commit's base revision. Sessions send it with every change, so
the check stays exact even when maintenance has removed the session's base
revision. A `Store.Commit` whose base revision is gone and whose changes
carry no `Change.Base` is checked against an empty base and says so in
`Result.Notes`: edits of existing files and deletes conflict instead of
being applied blindly.

Names of the form `stem~name.ext` were conflict siblings in earlier
versions. Such files that already exist stay ordinary notes (`Note.Conflict`
and `Collection.Conflicts` still report them, so they can be folded and
deleted), but a commit cannot create new ones.

## Races and retries

A commit reads the head, checks its changes against it, writes the new
snapshot and revision, and swaps the head from the version it read to the
new one. If another commit won the race (`ErrHeadMoved`), it waits a random
time (up to 2 ms after the first loss, doubling to at most 512 ms, or up to
twice the time one attempt took when that is longer, at most 2 s; it returns
early with the context's error) and checks again against the new head, which
may now report `ErrConflict`. After `WithRetries` retries (default 16) it
gives up with `ErrBusy`; nothing was committed, and the commit can be
retried. The check and the swap give every backend (memory, `Dir`, object
store, SQL) the same guarantee: of any number of writers from one base,
exactly one wins.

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
result (`Result.Replayed`) and writes nothing new, even if the head has
moved on since. Sessions use `<session ID>/<counter>` keys, so a retry after
a crash never applies the same changes twice.

## What a commit returns

`Result.Revision` is the new head. `Merged` says whether the head had moved
past the base (the changes were applied on top of it because none of their
paths had moved). `Notes` has readable remarks such as a missing base
revision, and `Events` has ignored changes as data. A commit that changes
nothing returns the current head and writes no revision.
