# Changelog

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/claude/interactive/v0.1.0...claude/interactive/v0.2.0) (2026-12-13)


### ⚠ BREAKING CHANGES

* **claude/interactive:** WithAutoAnswer, WithDialogRegistry, WithDialogContext and WithWatchInterval are renamed WatchAutoAnswer, WatchRegistry, WatchContext and WatchInterval. Non-UUID Spec.SessionID values are rejected with ErrInvalid.

### Bug Fixes

* **claude/interactive:** validate session IDs, fix WaitTurn and Watch edge cases, rename watch options ([#154](https://github.com/aurimasniekis/go-x/issues/154)) ([66b805e](https://github.com/aurimasniekis/go-x/commit/66b805ef171ea0e820b1f9e3a3cdb878e07e1438))

## 0.1.0 (2026-12-13)


### Features

* **claude/interactive:** add interactive module ([#135](https://github.com/aurimasniekis/go-x/issues/135)) ([4238ab4](https://github.com/aurimasniekis/go-x/commit/4238ab4fcd1657b87cefa26cc2c3266838ffc8ec))
