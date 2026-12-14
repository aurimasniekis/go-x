---
title: Merge rules and strict mode
weight: 20
summary: "How a commit merges onto a moved head (deprecated default), and the opt-in strict mode that rejects stale writes with ErrConflict like a git push: per-file rules, versions, retrying, races and idempotency."
---

> **Deprecated:** merging concurrent edits, and the conflict siblings it writes,
> will be removed in a later release, and rejecting stale writes (see
> [strict mode](#strict-mode-reject-stale-writes) below, `WithRejectStale`)
> will become the only mode. New code should use strict mode.

`Store.Commit(ctx, scope, base, changes, meta)` applies changes that were made
from revision `base`. If the head is still `base`, the changes apply as they
are. If another commit has landed in between, the changes are *merged* onto
the new head, file by file. Then the head moves by compare-and-swap. A commit
never fails because of content: it only fails on [validation](limits.md).

## Strict mode: reject stale writes

`memory.New(blobs, heads, memory.WithRejectStale())` makes the store behave
like `git push`. You cannot push a note that changed since you read it: the
write is rejected with `ErrConflict`. Nothing is merged, nothing is lost, and
no sibling note is created. Everything above about merging and siblings
applies only without the option.

Each changed path is checked on its own. The commit goes through only when
**none** of the paths it changes has moved; then the head moves by
compare-and-swap. Besides conflicts, a commit fails only on
[validation](limits.md).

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

### The conflict error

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
wins on the retry. The check and the head's compare-and-swap give every
backend (memory, `Dir`, object store, SQL) the same guarantee: of any number
of writers from one base, exactly one wins.

### Versions

A *version* is a file's content hash: the hex SHA-256 in `File.Blob`, or
`memory.Absent` for a file that does not exist. Equal content has an equal
version, so a writer that rewrites a note to what the head already has is not
in conflict. When the base revision has been removed by maintenance and a
change carries no `Change.Base`, the commit is checked against an empty base
and says so in `Result.Notes`: edits of existing files and deletes conflict
instead of being applied blindly.

Existing conflict siblings (`stem~name.ext`) stay ordinary notes, so they can
be folded and deleted, but a commit cannot create new ones.

## Per-file rules (default mode)

For every changed path, with **B** the file at the base, **M** the file at the
current head and **S** the commit's version:

| B → M | B → S | Result | Recorded as |
| --- | --- | --- | --- |
| unchanged | changed | S | |
| changed | unchanged | M | |
| same change | same change | that change | |
| edited | edited | three-way merge (below); if it is clean, the merged file | `merged` |
| edited | edited, overlapping | M stays; S is written as a conflict sibling | `sibling` |
| deleted | edited | S: an edit beats a delete | `edit-beats-delete` |
| edited | deleted | M: an edit beats a delete | `kept-edit` |
| absent | created, and M created it too | identical: taken once; different: merged against an empty file, which usually gives a sibling | `merged` / `sibling` |

Paths the commit did not touch always keep the head's version.

## Three-way merge of one file

- **Markdown with frontmatter:** keys merge one by one.
  - A key that only one side changed, added or removed takes that side.
  - Lists (`tags: [...]`) merge as sets. Items added on either side are
    kept, and items removed on either side are dropped.
  - A scalar that both sides set to different values takes the commit's
    value. The head's value is kept in the revision's merge record
    (`frontmatter` event, `Old`).
  - Unknown keys and comments are kept as they are.

  The body merges line by line with diff3. Edits to separate regions both
  apply. Edits that overlap or touch adjacent lines are a conflict.
- **Other files** merge line by line with diff3.

Two sessions that both append to the end of the same note always conflict:
diff3 sees two insertions at the same place and cannot order them, so one of
the appends becomes a sibling. With many writers appending to one shared
note, expect siblings and fold them in regularly, or give each writer its
own note.

The diff behind diff3 (Myers) is quadratic in the worst case: versions that
share almost no lines. So the line merges of one commit share a work budget,
`Limits.MergeSteps` (default about 16 million diff steps, tens of
milliseconds), across all of its files and retries. A file whose merge would
need more than is left is treated as not clean and the commit's version
becomes a sibling, so nothing is lost, and a hostile or unlucky commit
cannot pin a CPU however many files it touches. Ordinary edits, even dozens
of scattered ones in a 1 MiB note, stay far below the budget. The count is
of steps, not time, so the outcome does not depend on the machine. A merge
also stops when the commit's context ends.

## Conflict siblings

When a merge is not clean, nothing is lost. The head's version stays at the
path, and the commit's version is written next to it:

```text
notes/release.md          # the head's version
notes/release~ses-42.md   # the commit's version, "conflict: notes/release.md"
```

- The name part after `~` is the commit's `Meta.Session` made path-safe, or
  a short hash. A taken name gets `-2`, `-3`, ...
- Markdown siblings get `conflict: <path>` in their frontmatter.
  `Collection.Conflicts` lists every open sibling, and the index marks them.
- Siblings are ordinary notes. An agent, a person or a consolidation job
  folds the two versions into the note and deletes the sibling.
- New paths of the form `stem~name.ext` are reserved: a commit may change or
  delete an existing sibling, but cannot create one.

## Races and retries

A commit reads the head, merges in memory, writes the new snapshot and
revision, and swaps the head from the version it read to the new one. If
another commit won the race (`ErrHeadMoved`), it waits a random time (up to
2 ms after the first loss, doubling to at most 512 ms, or up to twice the
time one attempt took when that is longer, at most 2 s; it returns early
with the context's error) and merges again onto the new head. File merges
from earlier attempts are reused when the head's version of the file has
not changed. After `WithRetries` retries (default 16) it gives up with
`ErrBusy`; nothing was committed, and the commit can be retried.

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

## Per-path merge bases

`Change.Base` can name the content a change was made from when that is not
the file at the commit's base revision: the hex SHA-256 of that content, or
`memory.Absent`. Sessions send it with every change: the content they
checked out, or the merge base of a file that changed while a commit was
in flight. The next commit then merges against the right ancestor, even
when maintenance has removed the session's base revision.

## What a commit returns

`Result.Revision` is the new head. `Merged` says whether the head had moved
and the changes were merged onto it; with `WithRejectStale` it is always false.
`Siblings` lists the conflict siblings written. `Notes` has readable remarks
such as "edited here but deleted on main". `Events` has the same decisions
as data, and they are stored in `Revision.Merge` too. A commit that changes
nothing returns the current head and writes no revision.
