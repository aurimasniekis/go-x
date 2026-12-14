---
title: History and retention
weight: 60
summary: "Read the linear history (Log, Diff, Read at a revision), undo with Revert, and keep it bounded with Maintain: retention by age or count, and garbage collection with a grace period."
---

Each collection has one linear history. Every commit adds a revision with its
parent, snapshot, base, key, session, author, reason, time and merge record.
History is never rewritten, except by retention.

## Reading history

```go
c := store.Collection(scope)
revs, _ := c.Log(ctx, "notes/release.md", 10) // revisions that changed the file, newest first
old, _ := c.Read(ctx, revs[1].Hash, "notes/release.md")
diff, _ := c.Diff(ctx, revs[1].Hash, revs[0].Hash) // add, modify, delete per path
```

Methods that take a revision accept `""` for the head. `Diff` is the
exception: there `""` means an empty collection.

## Undo

`Revert(ctx, rev, path, meta)` commits the file as it was at `rev`, or
deletes it if it did not exist then. It adds a new revision, so the revert is
itself in the history.

## Retention

`Maintain(ctx, memory.Retention{...})` keeps a revision when **any** rule it
sets keeps it:

| Retention | Keeps |
| --- | --- |
| `{}` | everything (retention off) |
| `{KeepRevisions: 500}` | the 500 newest revisions |
| `{KeepDays: 90}` | revisions at most 90 days old |
| `{KeepDays: 90, KeepRevisions: 500}` | both: a revision goes only when it is older than 90 days *and* not among the newest 500 |
| `{KeepRevisions: 1}` | only the head: no history |

The head is always kept. The oldest kept revision becomes the new root, and
the kept revisions are rewritten onto it. Their hashes change, but their
snapshots do not. A commit racing with maintenance makes `Maintain` retry.
A session whose base revision was dropped keeps working: its next commit
merges against an empty base, which can only produce siblings, never lose
data.

## Garbage collection

With a backend that implements `BlobLister`, `Maintain` also deletes content
that nothing in the remaining history references. It does this in two
phases:

1. it records what is unreferenced now (stored in the collection);
2. a later `Maintain`, at least `Retention.Grace` after the first
   (default 7 days), deletes what was unreferenced both times.

This protects commits in flight, whose new objects are not referenced yet.
A commit also re-writes any object of its own that disappeared before its
head swap. Still, run `Maintain` when the collection is quiet if you can. A
negative `Grace` deletes at once, which is only safe when nothing commits to
the collection.

`MaintainReport` says how many revisions were kept and squashed, how many
objects were deleted and how many are pending.
