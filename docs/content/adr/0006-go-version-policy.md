---
title: "ADR 0006: Go version policy"
weight: 6
summary: "Only the latest stable Go minor release is supported; modules declare go 1.N.0."
---

**Status:** Accepted, 2026-12-12

## Context

A common policy is to support the two most recent Go releases, with the
`go` directive at the older one. While the repository was being set up,
some pinned tools (lefthook) already required the newest Go patch release,
and supporting the older release would have constrained both the tools and
the modules for little benefit to the intended consumers.

## Decision

- Support only the **latest stable Go minor release**.
- Every library module declares `go 1.N.0` for that release (no `toolchain`
  line), so any patch release of it works. `modules.json` records the
  version and `make structure` enforces it.
- CI tests with the latest stable Go. Tool modules under `scripts/` may
  require a later patch release when a tool needs it.
- When a new Go minor version ships, every module moves to it in one
  change.

## Consequences

- Modules can use the newest language and standard library features
  immediately.
- Consumers on the previous Go release cannot use new versions of these
  modules. Revisit this record if that becomes a problem for real users.
