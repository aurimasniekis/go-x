---
name: add-module
description: Add a new go-x library module (scaffold, register, design, test, document). Use when asked to create or add a module or library to this repository.
---

# Add a module

1. Pick the name and tier. The name is one lowercase word that says what
   the module provides, optionally under a grouping parent directory
   (`claude/headless`); the last segment is the package name, or the parent's for a `<parent>/core`
   module (ADR 0009). Forbidden:
   common, util, utils, helpers, shared, misc, base, vN segments, and a
   module inside another module. Tier `foundation` (standard library and other foundation
   siblings only) unless it needs third-party code (`feature`). If unclear, ask.
2. Scaffold and register:

   ```sh
   make new-module NAME=<name> TIER=<foundation|feature> DESC="<one line>"
   ```

   This creates the module, updates `modules.json`, regenerates the
   registries and runs `make check MODULE=<name>`.
3. Design the API against `docs/content/docs/design.md`: ctx first (carve-outs: pure local file I/O,
   `Close`/`Wait` with their own timeout), wrapped errors with
   package-prefixed sentinels, useful zero values, per-type `With…` options
   (`WithClock` for time, `WithRand`, `ErrInvalidOption`; no shared `Option`
   across unrelated types), panics only for documented programmer errors,
   documented concurrency safety, minimal exported surface. A module that
   owns SQL tables follows the "SQL tables" rules in `AGENTS.md`. Use `backoff`,
   `clock`, `apperr` and `redact` instead of new copies. Any `xxxtest`
   package gets a `doc.go`, an Example and `Run(t, newX)`.
4. Implement with tests (table-driven, parallel, fuzz for parsers,
   benchmarks for hot paths), runnable examples with doc comments,
   `doc.go`, `README.md`, and guides in `<name>/docs/<topic>.md` (front
   matter `title`, `weight`, `summary`). Replace every TODO from the
   scaffold.
5. `make fix MODULE=<name>`, then `make check MODULE=<name>` must pass.
6. Commit as `feat(<name>): add <name> module`. Do not tag; release-please
   proposes `v0.1.0` after merge.
