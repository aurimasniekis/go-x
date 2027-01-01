# Changelog

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/network/egress/v0.1.0...network/egress/v0.2.0) (2027-01-01)


### ⚠ BREAKING CHANGES

* **network/egress:** a rule set with a `destination.host` literal that can never match, now also one behind `?.` or `??`, or with a trailing dot in `endsWith` or `glob`, no longer compiles. Such a source does not load, and then everything is refused. Compile your rules with 0.2.0 before you upgrade.

### Features

* **network/egress:** allow WebSocket by an explicit rule, gateway/core 0.2.0 ([#671](https://github.com/aurimasniekis/go-x/issues/671)) ([fe633de](https://github.com/aurimasniekis/go-x/commit/fe633de69db33947000bce719720de606020a652))

## 0.1.0 (2027-01-01)


### Features

* **network/egress:** add network/egress module ([#653](https://github.com/aurimasniekis/go-x/issues/653)) ([1c82b7d](https://github.com/aurimasniekis/go-x/commit/1c82b7d64335c920f22d7ae31d1d8c1d846f800e))
