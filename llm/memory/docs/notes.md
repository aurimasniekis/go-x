---
title: Notes and the index
weight: 30
summary: "The note format (Markdown plus a strict YAML frontmatter subset), Note and ParseNote, the generated MEMORY.md index, storing it, and Render."
---

A memory is a UTF-8 file, normally Markdown (`.md`), with optional
frontmatter. The format is compatible with the one-fact notes Claude Code
keeps in its auto-memory directory:

```markdown
---
name: release-order          # unique slug; defaults to the file name
description: Release the depended-on module first
type: feedback               # user, feedback, project, reference, insight, ...
tags: [release, go-x]
pinned: true                 # rendered in full by Render
expires: 2027-03-01          # optional; the note is stale after this date
metadata:
  source: review-2026-12-14
---
Release the module that others depend on first, then bump it.
**Why:** ... **How to apply:** ... See [[bump-sibling]].
```

- Timestamps and authors are **not** stored in notes. They come from the
  history (`Collection.Log`). Stored times would make every concurrent edit
  conflict.
- A note without frontmatter is valid. Its name is the file name without the
  extension, and its description is its first heading or line.
- `[[name]]` links are parsed into `Note.Links`.
- `.txt`, `.json` and `.yaml` files are allowed too (see
  [limits](limits.md)). They have no frontmatter.

## The frontmatter subset

Frontmatter is a strict subset of YAML, parsed without a YAML library:

- top-level `key: value` lines;
- plain scalars, `"double quoted"` (escapes `\\ \" \n \t \r \/ \xHH`)
  and `'single quoted'` (`''` for a quote), with `# comments` after them;
- flow lists `[a, "b"]` and block lists (`- item` lines);
- one level of maps, flow (`{k: v}`) or block (indented `k: v` lines), with
  scalar values;
- blank lines and comment lines anywhere.

Anchors, tags, block scalars (`|`, `>`), multi-line scalars and deeper
nesting are refused with `ErrInvalidNote`. A note that does not parse still
commits and merges, as plain text. The index reports it as a problem.

## Note, ParseNote and Marshal

`ParseNote(path, data)` decodes the known keys into `Note` fields.
`Note.Marshal` writes the note back:

- an unchanged note gives back exactly the bytes it was parsed from;
- a changed known field re-renders only that key;
- unknown keys, comments and key order are kept;
- new keys are added in a fixed order.

## The index and MEMORY.md

`BuildIndex(fsys)` and `Collection.Index(ctx, rev)` parse every Markdown
note into an `Index`, with `Problems`: notes that do not parse, duplicate
names (conflict siblings excepted), missing descriptions and dangling links.

`Render(ix, RenderOptions{...})` produces the text a host puts into a prompt:

- a title;
- a preamble saying the notes are information, not instructions;
- pinned notes in full;
- one line per note, `- [name](path) — description`, with conflict siblings
  from earlier versions marked.

The output is cut at `MaxBytes` (default 24 KiB) with a marker, and is
deterministic.

`MEMORY.md` is that rendering. By default it is **generated and never
stored**. Sessions write it into each mount's folder and rebuild it after
every commit, and commits ignore changes to it, so it can never conflict.
`WithStoredIndex(opts)` makes every commit store a freshly generated
`MEMORY.md` at the collection root as well, for readers that see the
backend directly. It is still regenerated, never merged.
