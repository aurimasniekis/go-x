---
title: Adding a module
weight: 1
summary: "Propose, scaffold, design, implement and open a pull request for a new module."
---

## 1. Propose it

Open a "New module proposal" issue first. Settle these points:

- **Name:** a short lowercase word that says what the module provides
  (`ulid`, `retry`), optionally under a parent directory that groups
  related modules (`claude/headless`, `herdr/core`). The last segment is
  the package name, except that a `<parent>/core` module may take its
  parent's name (`policy/core` is package `policy`; see
  [ADR 0009](../../adr/0009-core-package-name.md)). `common`, `util`, `utils`, `helpers`, `shared`, `misc`,
  `base` and `vN` segments are rejected.
- **Tier:** `foundation` if it needs only the standard library and is
  broadly reusable; otherwise `feature`. See
  [design principles](../design.md#modules-and-tiers).
- **Scope:** the main types and functions, and what is explicitly out of
  scope.
- **Dependencies:** for feature modules, each third-party dependency and why
  it is needed.

## 2. Scaffold it

```sh
make new-module NAME=retry TIER=foundation DESC="Retries with backoff and jitter"
```

This creates `retry/` with `go.mod`, `doc.go`, `README.md`, `CHANGELOG.md`
and a placeholder `example_test.go`, and registers the module in
`modules.json`. The README table, the docs module pages, the release-please
config and `CODEOWNERS` are regenerated from it. It then runs
`make check MODULE=retry`. CI and Dependabot discover the new module with no
further edits.

## 3. Design the API

Before writing much code, check the API against the
[design principles](../design.md):

- [ ] The package name reads well at call sites: `retry.Do(ctx, fn)`.
- [ ] Every blocking or I/O function takes `ctx context.Context` first.
- [ ] Callers can branch on errors with `errors.Is` or `errors.As`.
- [ ] Zero values are useful, and options use functional options.
- [ ] Concurrency safety is documented on every exported type.
- [ ] The exported surface is minimal; the rest is unexported or in
  `internal/`.
- [ ] No package-level mutable state, no `init()`, no global logger.

## 4. Implement, test and document

- Replace the TODOs in `doc.go`, `README.md` and `example_test.go`.
- Write guides in `retry/docs/<topic>.md` for the tasks a user of the
  module has: each needs front matter with `title`, `weight` and
  `summary`. `make gen` turns the README, the guides and the `Example`
  functions into the module's section of this site
  ([ADR 0008](../../adr/0008-module-docs-sections.md)).
- In the README, link a guide as `docs/<topic>.md`: it opens the file on
  GitHub and the guide's page on this site. In a guide, link module code as
  `../file.go` and another module as `../../<module>`. `make gen-check`
  fails on a link to a file that is not in the repository.
- Write table-driven tests, fuzz tests for parsers and benchmarks for hot
  paths. See the [testing guide](../testing.md).
- Run `make check MODULE=retry` until it passes.

## 5. Open the pull request

Title it `feat(retry): add retry module`. After it merges, release-please
adds `retry/v0.1.0` to the combined release pull request. See
[releasing](releasing.md).
