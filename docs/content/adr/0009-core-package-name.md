---
title: "ADR 0009: Core modules take their parent's package name"
weight: 9
summary: "A module whose last segment is core may take its parent's name as its package name (policy/core is package policy), amending ADR 0007."
---

**Status:** Accepted, 2027-01-01. Amends [ADR 0007](0007-nested-module-paths.md).

## Context

ADR 0007 makes the last segment of a module name the package name. For a
module named `core` under a parent, that reads badly at call sites:
`core.Engine` says nothing about what the engine does, while
`policy.Engine` does.

## Decision

- A module whose last segment is `core`, and that has a parent segment, may
  take the parent's name as its package name: `policy/core` is package
  `policy`, imported from `.../policy/core`. The scaffold writes the parent's
  name for a new `<parent>/core` module.
- Existing modules keep their package names: `llm/core` and `herdr/core`
  are package `core`. Renaming a package is a breaking change and is not
  needed.
- The rest of ADR 0007 stands: the module path and tags are unchanged, a
  parent directory is never a module, and other segments still name their
  package (`claude/headless` is package `headless`).

## Consequences

- Callers read `policy.New` and `policy.Engine`; the import path still ends
  in `core`, so the module is found where its name says.
- Two packages with the same name in one program are aliased at the import,
  as ADR 0007 already allows.
- The structure check and the docs generator read the package name from the
  Go source, so they need no change for a `<parent>/core` module.
