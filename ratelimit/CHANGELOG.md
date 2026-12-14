# Changelog

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/ratelimit/v0.2.0...ratelimit/v0.3.0) (2026-12-14)


### Features

* **ratelimit:** transactional backoff store, next-ready query and pause ([#295](https://github.com/aurimasniekis/go-x/issues/295)) ([f4cd370](https://github.com/aurimasniekis/go-x/commit/f4cd37022bc7793745e0001acd7cd1bd617386a9))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/ratelimit/v0.1.0...ratelimit/v0.2.0) (2026-12-13)


### Features

* **ratelimit:** refuse Backoff.Attempt with no keys ([#190](https://github.com/aurimasniekis/go-x/issues/190)) ([22a7b79](https://github.com/aurimasniekis/go-x/commit/22a7b79b2dd662364a4434a16c45d13e5e2ef358))

## 0.1.0 (2026-12-13)


### Features

* **ratelimit:** add ratelimit module ([#55](https://github.com/aurimasniekis/go-x/issues/55)) ([9f715d6](https://github.com/aurimasniekis/go-x/commit/9f715d61b386d7ce4ed2811039933e7d4b5275a1))


### Bug Fixes

* **ratelimit:** count started attempts monotonically so Attempt cannot be fooled by withdrawals ([#74](https://github.com/aurimasniekis/go-x/issues/74)) ([423e71b](https://github.com/aurimasniekis/go-x/commit/423e71bd4e219bb982e52a1536f67ecb793eabcb))
