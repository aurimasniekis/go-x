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
snapshots do not. A commit racing with maintenance makes `Maintain` retry
(after the store's retries it fails with `ErrHeadMoved`).

A session whose base revision was dropped keeps working. Sessions send the
content each change was made from with the change (`Change.Base`, see
[merging](merging.md)), so their edits and deletes merge exactly as they
would against the revision. Edits still need that content to merge line by
line: once maintenance deleted it, an edit main also changed becomes a
sibling. Nothing is lost either way.

A plain `Store.Commit` whose base was dropped and whose changes carry no
`Change.Base` merges against an empty base and says so in `Result.Notes`.
Its deletes then cannot be checked against main, so a file it deletes that
still exists is kept, with a `MergeKeptEdit` event and a note. Pick a
retention that outlives your longest session.

## Garbage collection

With a backend that implements `BlobLister`, `Maintain` also deletes content
that nothing in the remaining history references. It does this in two
phases:

1. it records what is unreferenced now (stored in the collection);
2. a later `Maintain`, at least `Retention.Grace` after the first
   (default 7 days), deletes what was unreferenced both times **and** has
   not been touched within the last `Grace`.

The touch is a write barrier. Content is addressed by its hash, so a commit
can bring back content that was garbage a moment ago: a note re-created
with the same bytes, a `Revert`, an empty file. Before a commit moves the
head, it touches every object it wrote (`BlobLister.Touch`, with the
store's clock), and `BlobLister.Delete` removes an object only when it was
not touched since `Maintain`'s cutoff, atomically with respect to the
touch. So an object that comes back into use while `Maintain` is deleting
is kept, whichever of the two gets there first. This holds as long as each
commit and each `Maintain` run finishes within `Grace`, and the clocks of
the processes sharing a backend agree to well within it.

A negative `Grace` deletes unreferenced objects at once, touched or not,
which is only safe when nothing commits to the collection.

`MaintainReport` says how many revisions were kept and squashed, how many
objects were deleted and how many are pending.
