---
title: "ADR 0002: Dependency tiers"
weight: 2
summary: "Foundation modules use the standard library only; feature modules may use justified dependencies; enforced by make structure."
---

**Status:** Accepted, 2026-12-12

## Context

Some modules are small building blocks used everywhere; others are larger
features with third-party dependencies. Without rules, building blocks
gradually start depending on features, cycles appear, and consumers of a
tiny module inherit a large dependency graph.

## Decision

- Two tiers, recorded per module in `modules.json`:
  - **foundation**: standard library only (plus other foundation modules),
    tests included;
  - **feature**: may depend on foundation modules and on justified
    third-party libraries.
- Foundation never imports feature. No cycles between modules. A feature
  module may import another feature module only when that module appears in
  its `allow` list in `modules.json`, justified in the pull request.
- No module, package or directory is named `common`, `util`, `utils`,
  `helpers`, `shared`, `misc` or `base`.
- `gox check-structure` (`make structure`) enforces this in CI by parsing
  every import and `go.mod` file. depguard was considered, but it cannot
  express rules that depend on the manifest.

## Consequences

- Foundation modules stay cheap to depend on.
- Each exception (`allow`) is visible in one file and reviewed.
- Moving a module between tiers is a manifest change plus whatever the check
  then requires.
