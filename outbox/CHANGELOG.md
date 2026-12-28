# Changelog

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/outbox/v0.4.0...outbox/v0.5.0) (2026-12-28)


### Features

* **outbox:** give up the first waiting message by hand ([#592](https://github.com/aurimasniekis/go-x/issues/592)) ([e6a5f34](https://github.com/aurimasniekis/go-x/commit/e6a5f344844084c7bf64bcd20cb64732e4c6016e))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/outbox/v0.3.0...outbox/v0.4.0) (2026-12-22)


### Features

* **outbox:** dead-letter permanent publish errors at once ([#471](https://github.com/aurimasniekis/go-x/issues/471)) ([c44a493](https://github.com/aurimasniekis/go-x/commit/c44a4934273767ebaa88b062b3d36199a626a688))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/outbox/v0.2.1...outbox/v0.3.0) (2026-12-21)


### Features

* **outbox:** list dead-lettered messages with Relay.ListDead ([#455](https://github.com/aurimasniekis/go-x/issues/455)) ([59cba06](https://github.com/aurimasniekis/go-x/commit/59cba06e0b969d4a7243641f9b5c4df42bd854f8))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/outbox/v0.2.0...outbox/v0.2.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/outbox/v0.1.0...outbox/v0.2.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **outbox:** the default table is renamed from `outbox` to `event_outbox`, it is now STRICT, time columns are Unix milliseconds instead of microseconds, and generated message IDs are `evt_`-prefixed. `Install` refuses an old table. Migrate an existing database once, before starting the new version (existing IDs are kept as they are; `Install` afterwards creates the indexes):

### Features

* **outbox:** event_outbox table, milliseconds, STRICT, Verify, KeepDead purge ([#407](https://github.com/aurimasniekis/go-x/issues/407)) ([e104431](https://github.com/aurimasniekis/go-x/commit/e104431537afc62d23b5886fe7270d737843dd89))

## 0.1.0 (2026-12-14)


### Features

* **outbox:** add transactional outbox and relay module ([#321](https://github.com/aurimasniekis/go-x/issues/321)) ([5a0ebfa](https://github.com/aurimasniekis/go-x/commit/5a0ebfa706d94dc7edd3b61e7b0912257e82f3a4))
