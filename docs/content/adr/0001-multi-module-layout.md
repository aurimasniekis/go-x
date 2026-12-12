---
title: "ADR 0001: Multi-module layout"
weight: 1
summary: "One Go module per library directory, path-prefixed tags, generated go.work, no replace directives."
---

**Status:** Accepted, 2026-12-12

## Context

The repository holds many unrelated libraries (`ulid`, later `auth`, `llm`,
`web`, ...). Consumers must be able to depend on one without pulling in the
others' dependencies, and pin each independently. A single module would
version everything together, so a breaking change in `llm` would force a
major version for `ulid` users too.

## Decision

- Each top-level library directory is its own Go module,
  `github.com/aurimasniekis/go-x/<name>`. There is no root `go.mod`.
- Tags are path-prefixed, `<name>/vX.Y.Z`, as the `go` command requires for
  modules in subdirectories.
- `go.work` is generated locally by `make work` and never committed.
  `replace` directives are never committed.
- CI tests every module twice: in workspace mode (all modules at HEAD) and
  with `GOWORK=off` (against published versions, as consumers see them).
- `modules.json` lists every module. Tooling discovers modules from it, so
  adding one needs no workflow edits.

## Consequences

- Independent versions, changelogs and dependency graphs per module.
- Inter-module changes need ordered releases: release the dependency, then
  bump the dependent (see the releasing guide). Isolated-mode CI catches a
  module that only works with unreleased sibling code.
- Repository tooling has to handle many modules; `gox` and the Makefile do,
  with tests.
