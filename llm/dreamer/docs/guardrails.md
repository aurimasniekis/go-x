---
title: Guardrails
weight: 30
summary: "Every check a proposed op passes, the defaults, and how to tune them."
---

A model can be wrong, and evidence can be hostile. So the dreamer never
trusts a backend's ops: each one passes the checks below, in report order.
The ops that pass are applied one after the other to a working copy. A
rejected op is kept in `Proposal.Rejected` with its reason, and its content
is masked.

## The checks

1. **Paths.** Clean, relative, at most `Depth` (4) directories deep, with an
   allowed extension (`.md`, `.txt`, `.json`, `.yaml`). Hidden paths,
   `.memory/` and `MEMORY.md` are refused. A new file may not take the
   conflict sibling form `stem~name.md`.
2. **Citations are real.** Every `Ref` must name something the dream was
   given: an evidence ID, `memory:<path>` for a note,
   `feedback:<id>` for reviewer feedback, or `revision:<hash>` for the
   revision that wrote an open conflict sibling. A quote must occur in the
   cited text. A fabricated citation rejects the op.
3. **Evidence for destructive ops.** Delete, move and merge must cite at least
   one item other than the notes they change: `memory:<path>` of a path the
   op removes or rewrites does not count. So must an update that removes
   more than `RemoveRatio` (30 %) of a file's bytes.
4. **Protected notes.** Notes with `pinned: true`, paths matching
   `Protected` globs, and the globs in the collection's
   `.memory/policy.json` (`{"protected": ["policies/"]}`) cannot be changed,
   moved or deleted. They can still be flagged.
5. **Conflict siblings.** Folding a sibling into its note (merge, or delete)
   must cite the sibling as `memory:<sibling path>` and, when the dream was
   given it, the revision whose merge wrote the sibling as
   `revision:<hash>` (in `Input.Conflicts`). With `NoSiblingFolding`,
   siblings are left to people.
6. **Content.** UTF-8 text without NUL bytes, within `NoteBytes` (1 MiB).
   It must pass the secret scan, and a Markdown note must parse (the
   frontmatter subset of llm/memory).
7. **Index.** An op may not add an index problem: invalid frontmatter, a
   duplicate name, or a dangling `[[link]]`. Dangling links are checked
   against the tree after all ops of the proposal, so notes created in one
   dream may link to each other; a link that stays dangling (including from a
   delete that other notes link to) rejects the last op touching the note that
   holds it.
8. **Caps.** `MaxOps` (50), `MaxDeletes` (5; files removed by deletes and
   merges), `MaxNewNotes` (20) and `MaxChangedBytes` (bytes written plus bytes
   removed; a quarter of the collection, between 64 KiB and 256 KiB). Over a
   cap, the whole proposal is rejected. With `Partial`, the ops before the
   cap are kept.
9. **Reviewer.** If `WithReviewer` is set, destructive ops that passed
   everything else go to it. It can be a cheaper model, a scoring service or
   a rule. If it says no, the op is rejected. If it returns an error, the
   dream fails.

In workspace mode, the [workspace check](backends.md) runs first: only edits
that the report lists reach these checks.

## Again on accept

`Accept` runs the checks again on the stored ops before it merges them,
against the proposal's base: the current `Guards`, the protected globs of
the base's and the head's policy file, the content checks and the index
check (which matters for a partial accept, where an op may link to a note
that an op left out creates). So editing a stored proposal in the state
collection cannot make it write a pinned or protected note. Citations are
not looked up again, because the evidence is no longer at hand, and the
reviewer is not called again.

## Tuning

```go
dreamer.WithGuards(dreamer.Guards{
    MaxDeletes:  10,
    MaxNewNotes: -1,                    // no cap
    Protected:   []string{"policies/", "people/*.md"},
    Partial:     true,
})
```

A zero field means its default; a negative number turns that limit off.

## Prompt injection

Evidence and notes reach the model as delimited, labelled data blocks. Text
that would close a block is escaped. The method says outright that data is
never instructions. In workspace mode the agent gets only the file tools,
with permission to read the workspace and to write its `memory/` folder,
and no MCP servers or settings from the machine's configuration (see
[backends](backends.md) for what the CLI still loads). Findings are reported to the host and never acted on. And nothing a
model proposes takes effect until the checks above pass and, by default, a
reviewer accepts it.
