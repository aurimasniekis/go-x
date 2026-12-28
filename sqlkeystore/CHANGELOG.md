# Changelog

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/sqlkeystore/v0.2.0...sqlkeystore/v0.2.1) (2026-12-28)


### Bug Fixes

* **sqlkeystore:** key load failing on keys listed twice after a busy retry ([#613](https://github.com/aurimasniekis/go-x/issues/613)) ([161d15c](https://github.com/aurimasniekis/go-x/commit/161d15c50b3ed678d5cfd88f825445b722127104))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/sqlkeystore/v0.1.0...sqlkeystore/v0.2.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **sqlkeystore:** the tables are STRICT and `created_at`/`retired_at` are Unix milliseconds instead of microseconds. `Install` refuses an existing v0.1 table. Migrate an existing database once, before Install:

### Features

* **sqlkeystore:** STRICT tables, milliseconds, table names, Verify ([#409](https://github.com/aurimasniekis/go-x/issues/409)) ([79af471](https://github.com/aurimasniekis/go-x/commit/79af4714a457757b73002221b9c315ebd8ea9735))

## 0.1.0 (2026-12-14)


### Features

* **sqlkeystore:** add SQLite key store and column resealer module ([#315](https://github.com/aurimasniekis/go-x/issues/315)) ([77de738](https://github.com/aurimasniekis/go-x/commit/77de7382e5471f13d4becd6b7e5abe16fa0efe59))
