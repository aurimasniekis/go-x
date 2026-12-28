# Changelog

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/changefeed/v0.3.1...changefeed/v0.4.0) (2026-12-28)


### Features

* **changefeed:** name the newest change in a position with within ([#600](https://github.com/aurimasniekis/go-x/issues/600)) ([bc86617](https://github.com/aurimasniekis/go-x/commit/bc86617873c5f067e6f8e22d0c84935d52595105))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/changefeed/v0.3.0...changefeed/v0.3.1) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/changefeed/v0.2.1...changefeed/v0.3.0) (2026-12-28)


### Features

* **changefeed:** start live with the changes of the last seconds ([#594](https://github.com/aurimasniekis/go-x/issues/594)) ([037c440](https://github.com/aurimasniekis/go-x/commit/037c44079e8ad217836072c1f544660b281896d3))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/changefeed/v0.2.0...changefeed/v0.2.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/changefeed/v0.1.0...changefeed/v0.2.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **changefeed:** `changes.at` is now Unix milliseconds (was microseconds), the table is STRICT, and `Install` returns an error wrapping `ErrSchemaMismatch` for an existing non-STRICT `changes` table. Migrate an existing database once, before starting the new version:

### Features

* **changefeed:** milliseconds, STRICT table, Verify, table option, WithPollEvery ([#404](https://github.com/aurimasniekis/go-x/issues/404)) ([86f4a8a](https://github.com/aurimasniekis/go-x/commit/86f4a8ae4672b0f46ce2bfdaf4849fc5802a3981))

## 0.1.0 (2026-12-14)


### Features

* **changefeed:** add durable change log with SSE watch module ([#317](https://github.com/aurimasniekis/go-x/issues/317)) ([d0ff4fd](https://github.com/aurimasniekis/go-x/commit/d0ff4fdd24fa8f657e1d4c4d6a4d50ddf5f1e2d9))
