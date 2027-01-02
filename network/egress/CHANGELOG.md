# Changelog

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/network/egress/v0.3.2...network/egress/v0.4.0) (2027-01-02)


### Features

* **network/egress:** explain lookups and name the rule that blocks ([#712](https://github.com/aurimasniekis/go-x/issues/712)) ([f195024](https://github.com/aurimasniekis/go-x/commit/f19502437abec227568ab49f89ad0c2c071fb9d6))

## [0.3.2](https://github.com/aurimasniekis/go-x/compare/network/egress/v0.3.1...network/egress/v0.3.2) (2027-01-02)


### Bug Fixes

* **network/egress:** require policy/live 0.2.0, whose values state their age ([#690](https://github.com/aurimasniekis/go-x/issues/690)) ([35c1754](https://github.com/aurimasniekis/go-x/commit/35c17542a09f52bdb11f87cde3fc93a855d1af0f))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/network/egress/v0.3.0...network/egress/v0.3.1) (2027-01-02)


### Bug Fixes

* **network/egress:** require gateway/core 0.3.2 ([#685](https://github.com/aurimasniekis/go-x/issues/685)) ([32d8f86](https://github.com/aurimasniekis/go-x/commit/32d8f866abd6f774f6fc691973adf42457ea42fd))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/network/egress/v0.2.0...network/egress/v0.3.0) (2027-01-02)


### Features

* **network/egress:** add Decider.Explain ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** add header and response limit obligations ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** add TunnelExceptions from inspection settings ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** endpoints, obligations, Explain and policy age ([#681](https://github.com/aurimasniekis/go-x/issues/681)) ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** judge service endpoints by name ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))


### Bug Fixes

* **network/egress:** bind response transforms and limit to approvals ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** name the rule that refuses a tunnel ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** re-decide open flows by the maximum policy age ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** refuse a nil pointer given to WithApprovals ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** refuse endpoint transforms before an approval ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** refuse IPv4-mapped inspection exceptions ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))
* **network/egress:** refuse nil pointer rule sources ([d6af4bc](https://github.com/aurimasniekis/go-x/commit/d6af4bc993694e5cc888d17149f8974490f86bb6))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/network/egress/v0.1.0...network/egress/v0.2.0) (2027-01-01)


### ⚠ BREAKING CHANGES

* **network/egress:** a rule set with a `destination.host` literal that can never match, now also one behind `?.` or `??`, or with a trailing dot in `endsWith` or `glob`, no longer compiles. Such a source does not load, and then everything is refused. Compile your rules with 0.2.0 before you upgrade.

### Features

* **network/egress:** allow WebSocket by an explicit rule, gateway/core 0.2.0 ([#671](https://github.com/aurimasniekis/go-x/issues/671)) ([fe633de](https://github.com/aurimasniekis/go-x/commit/fe633de69db33947000bce719720de606020a652))

## 0.1.0 (2027-01-01)


### Features

* **network/egress:** add network/egress module ([#653](https://github.com/aurimasniekis/go-x/issues/653)) ([1c82b7d](https://github.com/aurimasniekis/go-x/commit/1c82b7d64335c920f22d7ae31d1d8c1d846f800e))
