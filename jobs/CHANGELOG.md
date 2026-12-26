# Changelog

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/jobs/v0.2.1...jobs/v0.3.0) (2026-12-26)


### Features

* **jobs:** add Scheduler for periodic tasks that can be listed and started ([#514](https://github.com/aurimasniekis/go-x/issues/514)) ([ebea54f](https://github.com/aurimasniekis/go-x/commit/ebea54fd2450753caa7013b4016fdcab9c31cfd6))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/jobs/v0.2.0...jobs/v0.2.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/jobs/v0.1.1...jobs/v0.2.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **jobs:** the jobs table is STRICT, times are Unix milliseconds instead of microseconds, and `lease_until` is now `lease_expires_at`. `Install` refuses an existing table with the old columns. Migrate an existing database with:

### Features

* **jobs:** STRICT table, millisecond times, WithTable, Verify ([#408](https://github.com/aurimasniekis/go-x/issues/408)) ([2bcdc5a](https://github.com/aurimasniekis/go-x/commit/2bcdc5ae9fee83378cb444047a97ca1361960cd4))

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/jobs/v0.1.0...jobs/v0.1.1) (2026-12-13)


### Bug Fixes

* **jobs:** report failed jobs when requeue errors and recover hook panics ([#191](https://github.com/aurimasniekis/go-x/issues/191)) ([a85eb3f](https://github.com/aurimasniekis/go-x/commit/a85eb3f3ffe0ac820f24856d25b0f59f6cdde741))

## 0.1.0 (2026-12-13)


### Features

* **jobs:** add jobs module ([#128](https://github.com/aurimasniekis/go-x/issues/128)) ([6704198](https://github.com/aurimasniekis/go-x/commit/6704198cea80b33faf59034a5aed2fe067e0e78b))
