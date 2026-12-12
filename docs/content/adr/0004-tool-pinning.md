---
title: "ADR 0004: Tool pinning"
weight: 4
summary: "Each developer tool is pinned with a tool directive in its own module under scripts/tools/."
---

**Status:** Accepted, 2026-12-12

## Context

Linters and other tools must be identical locally and in CI, or results
differ ("passes on my machine"). Options: `go install tool@version` lines in
scripts, a `tools.go` file, or Go 1.24+ `tool` directives.

## Decision

- Pin each tool with a `tool` directive in **its own module** under
  `scripts/tools/<tool>/`: golangci-lint, govulncheck, apidiff, actionlint,
  lefthook and Hugo.
- `make tools` runs `go install tool` in each directory with
  `GOBIN=.bin`. Make rebuilds a binary only when its `go.mod` or `go.sum`
  changes, and CI caches `.bin/`.
- Dependabot updates the tool modules like any other module.
- Markdown and YAML linters are not Go programs: their versions are pinned in
  the Makefile and run through `npx` and `uvx`.

A single shared tools module was tried first. Under minimal version
selection the tools' dependency graphs interfered: Hugo's requirements
upgraded a YAML library that actionlint no longer compiled against, and
golangci-lint's broke lefthook. golangci-lint's maintainers discourage
installing it as a Go tool for exactly this reason. One module per tool
removes the interference.

## Consequences

- Reproducible tools with checksums in `go.sum`, updated by Dependabot.
- A few more `go.mod` files, listed as tooling in `modules.json` and exempt
  from release and tier rules.
