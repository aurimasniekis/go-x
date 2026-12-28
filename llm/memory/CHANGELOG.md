# Changelog

## [0.4.2](https://github.com/aurimasniekis/go-x/compare/llm/memory/v0.4.1...llm/memory/v0.4.2) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.4.1](https://github.com/aurimasniekis/go-x/compare/llm/memory/v0.4.0...llm/memory/v0.4.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/llm/memory/v0.3.0...llm/memory/v0.4.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **llm/memory:** the SQL backend's time column is now `touched_at` in milliseconds (was `touched` in nanoseconds), and `CreateTables` returns an error wrapping `ErrSchemaMismatch` on an existing old table. Migrate an existing database once, before starting the new version (use your table prefix instead of `memory_`):

### Features

* **llm/memory:** store SQL times in milliseconds, STRICT tables, verify schema ([#402](https://github.com/aurimasniekis/go-x/issues/402)) ([5d4b7bd](https://github.com/aurimasniekis/go-x/commit/5d4b7bd635f750af93299ec334ce59029b4972bd))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/llm/memory/v0.2.0...llm/memory/v0.3.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **llm/memory:** Commit never merges. Handle `ErrConflict` where you commit (re-read, redo, retry; see docs/conflicts.md). Removed: `Result.Merged`, `Result.Siblings`, `Result.Events`, `MergeEvent` and the `Merge*` constants, `MergeRecord`, `Revision.Merge`, `Collection.Conflicts`, `Note.Conflict`, `Limits.MergeSteps` and `DefaultMergeSteps`. Names of the form `stem~name.ext` are no longer reserved. `WithRejectStale` is deprecated and does nothing.

### Features

* **llm/memory:** reject stale writes only, remove merging and conflict siblings ([#390](https://github.com/aurimasniekis/go-x/issues/390)) ([3a2eef7](https://github.com/aurimasniekis/go-x/commit/3a2eef786f9af5d3505508ead04e5ae58170b529))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/llm/memory/v0.1.2...llm/memory/v0.2.0) (2026-12-14)


### Features

* **llm/memory:** add WithRejectStale to reject stale writes with ErrConflict ([#376](https://github.com/aurimasniekis/go-x/issues/376)) ([76a3d5e](https://github.com/aurimasniekis/go-x/commit/76a3d5e087abaf1ac974fa18b513c7de26d118ba))

## [0.1.2](https://github.com/aurimasniekis/go-x/compare/llm/memory/v0.1.1...llm/memory/v0.1.2) (2026-12-14)


### Bug Fixes

* **llm/memory:** close the Dir touch/delete races that lost touched blobs ([#366](https://github.com/aurimasniekis/go-x/issues/366)) ([0d708de](https://github.com/aurimasniekis/go-x/commit/0d708de942d7245db3faeee34fc075d70a21bc0e))

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/llm/memory/v0.1.0...llm/memory/v0.1.1) (2026-12-14)


### Bug Fixes

* **llm/memory:** bump objstore to v0.1.1 and drop the put retry ([#364](https://github.com/aurimasniekis/go-x/issues/364)) ([17dc1eb](https://github.com/aurimasniekis/go-x/commit/17dc1ebc0012f7e7b34221580913f404ee3e8bb5))

## 0.1.0 (2026-12-14)


### Features

* **llm/memory:** add llm/memory module ([#346](https://github.com/aurimasniekis/go-x/issues/346)) ([4c17dfe](https://github.com/aurimasniekis/go-x/commit/4c17dfe34c72d9b2155b907326d137f0069b2509))
