---
title: Merge rules
weight: 20
summary: "How a commit merges onto a moved head: the per-file rules, line-level diff3, frontmatter merging, conflict siblings, edit-beats-delete, retries and idempotency."
---

`Store.Commit(ctx, scope, base, changes, meta)` applies changes that were made
from revision `base`. If the head is still `base`, the changes apply as they
are. If another commit has landed in between, the changes are *merged* onto
the new head, file by file. Then the head moves by compare-and-swap. A commit
never fails because of content: it only fails on [validation](limits.md).

## Per-file rules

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
another commit won the race (`ErrHeadMoved`), it merges again onto the new
head. After `WithRetries` attempts (default 8) it gives up with `ErrBusy`;
nothing was committed, and the commit can be retried.

## Idempotent commits

A commit with `Meta.Key` set is idempotent. When a revision with that key
already exists between the base and the head, `Commit` returns that earlier
result (`Result.Replayed`) and writes nothing new. Sessions use
`<session ID>/<counter>` keys, so a retry after a crash never applies the
same changes twice.

## Per-path merge bases

`Change.Base` can name the content a change was made from when that is not
the file at the commit's base revision: the hex SHA-256 of that content, or
`memory.Absent`. Sessions use it for files that changed while a commit was
in flight, so the next commit merges them against the right ancestor.

## What a commit returns

`Result.Revision` is the new head. `Merged` says whether the head had moved.
`Siblings` lists the conflict siblings written. `Notes` has readable remarks
such as "edited here but deleted on main". `Events` has the same decisions
as data, and they are stored in `Revision.Merge` too. A commit that changes
nothing returns the current head and writes no revision.
