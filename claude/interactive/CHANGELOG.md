# Changelog

## [0.2.2](https://github.com/aurimasniekis/go-x/compare/claude/interactive/v0.2.1...claude/interactive/v0.2.2) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/claude/interactive/v0.2.0...claude/interactive/v0.2.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))
* **deps:** bump the other group across 6 directories with 4 updates ([#445](https://github.com/aurimasniekis/go-x/issues/445)) ([66f0352](https://github.com/aurimasniekis/go-x/commit/66f03526aecb99ee9d525ed4a79a461fc0aea55b))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/claude/interactive/v0.1.0...claude/interactive/v0.2.0) (2026-12-13)


### ⚠ BREAKING CHANGES

* **claude/interactive:** WithAutoAnswer, WithDialogRegistry, WithDialogContext and WithWatchInterval are renamed WatchAutoAnswer, WatchRegistry, WatchContext and WatchInterval. Non-UUID Spec.SessionID values are rejected with ErrInvalid.

### Bug Fixes

* **claude/interactive:** validate session IDs, fix WaitTurn and Watch edge cases, rename watch options ([#154](https://github.com/aurimasniekis/go-x/issues/154)) ([66b805e](https://github.com/aurimasniekis/go-x/commit/66b805ef171ea0e820b1f9e3a3cdb878e07e1438))

## 0.1.0 (2026-12-13)


### Features

* **claude/interactive:** add interactive module ([#135](https://github.com/aurimasniekis/go-x/issues/135)) ([4238ab4](https://github.com/aurimasniekis/go-x/commit/4238ab4fcd1657b87cefa26cc2c3266838ffc8ec))
