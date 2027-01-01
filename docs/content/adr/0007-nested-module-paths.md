---
title: "ADR 0007: Nested module paths"
weight: 7
summary: "Related modules may share a parent directory (claude/headless, claude/settings); the last segment is the package name."
---

**Status:** Accepted, 2026-12-12

**Amended by:** [ADR 0009](0009-core-package-name.md): a `<parent>/core` module may take its parent's name as its package name.

## Context

ADR 0001 put every module in a top-level directory with a one-word name.
Some libraries form families: `claude/headless` (drive `claude -p`) and
`claude/settings` (generate Claude Code configuration), or `herdr/core`.
Flattening them (`claudeheadless`, `claudesettings`) loses the grouping and
reads badly at import sites.

## Decision

- A module name is one or more slash-separated segments, each
  `[a-z][a-z0-9]*`: `ulid`, `claude/headless`. The module path is
  `github.com/aurimasniekis/go-x/<name>`, tags are `<name>/vX.Y.Z`
  (`claude/headless/v0.1.0`), and the package name is the last segment
  (`headless`).
- A parent directory (`claude/`) is never a module, and no module contains
  another module, so every file belongs to at most one module.
- Segments of the form `vN` are rejected, because the go command reads them
  as major version suffixes.
- Tooling handles nested names everywhere: structure checks and generators
  (`gox`), release-please (its tag parser takes the component up to the
  last separator), the CI matrix (artifact names replace `/` with `-`), the
  Dependabot directory globs (`/*/*`) and the tag ruleset (`**/v*`).

## Consequences

- Families of modules read naturally: `headless.New`, `settings.Render`,
  imported from `.../claude/headless` and `.../claude/settings`.
- Package names like `core` or `settings` are generic on their own;
  callers can alias the import when two collide.
