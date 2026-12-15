# Changelog

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/changefeed/v0.1.0...changefeed/v0.2.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **changefeed:** `changes.at` is now Unix milliseconds (was microseconds), the table is STRICT, and `Install` returns an error wrapping `ErrSchemaMismatch` for an existing non-STRICT `changes` table. Migrate an existing database once, before starting the new version:

### Features

* **changefeed:** milliseconds, STRICT table, Verify, table option, WithPollEvery ([#404](https://github.com/aurimasniekis/go-x/issues/404)) ([86f4a8a](https://github.com/aurimasniekis/go-x/commit/86f4a8ae4672b0f46ce2bfdaf4849fc5802a3981))

## 0.1.0 (2026-12-14)


### Features

* **changefeed:** add durable change log with SSE watch module ([#317](https://github.com/aurimasniekis/go-x/issues/317)) ([d0ff4fd](https://github.com/aurimasniekis/go-x/commit/d0ff4fdd24fa8f657e1d4c4d6a4d50ddf5f1e2d9))
