# Changelog

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/sqlmigrate/v0.2.0...sqlmigrate/v0.3.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **sqlmigrate:** the migrations table is now `STRICT` with `INTEGER` columns and `applied_at` in Unix milliseconds (was `BIGINT` and microseconds). A database created by an earlier release has the old table, and `Up`/`Status` return `ErrSchema` for it until it is converted. Convert it before upgrading, in one transaction:

### Features

* **sqlmigrate:** _up/_down file names, ImportLegacy and a STRICT millisecond migrations table ([#401](https://github.com/aurimasniekis/go-x/issues/401)) ([bb94ed6](https://github.com/aurimasniekis/go-x/commit/bb94ed69e9e461324beaa4f904f11d4e80060094))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/sqlmigrate/v0.1.0...sqlmigrate/v0.2.0) (2026-12-13)


### Features

* **sqlmigrate:** support no-transaction migrations, goose history import and pruned pre-migration snapshots ([#237](https://github.com/aurimasniekis/go-x/issues/237)) ([2753196](https://github.com/aurimasniekis/go-x/commit/27531964a57eefed465488ea4128a543fb0a267b))


### Bug Fixes

* **sqlmigrate:** recover a panicking Func and clarify Func errors ([#198](https://github.com/aurimasniekis/go-x/issues/198)) ([be18894](https://github.com/aurimasniekis/go-x/commit/be1889416f2b7fccd57075d68686d44b4de09b44))

## 0.1.0 (2026-12-13)


### Features

* **sqlmigrate:** add sqlmigrate module ([#105](https://github.com/aurimasniekis/go-x/issues/105)) ([ecbcfd6](https://github.com/aurimasniekis/go-x/commit/ecbcfd68a9e1012f581ab5fa7164f6e2e8eb16ce))
