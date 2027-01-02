# Changelog

## [0.8.0](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.7.2...auth/oauth/v0.8.0) (2027-01-02)


### Features

* **auth/oauth:** accept a repeated refresh token on request ([1449dc3](https://github.com/aurimasniekis/go-x/commit/1449dc31e987991970cdc6b55cd96dd5d89212ad))
* **auth/oauth:** add event refresh_repeated, reason repeated_refresh ([1449dc3](https://github.com/aurimasniekis/go-x/commit/1449dc31e987991970cdc6b55cd96dd5d89212ad))
* **auth/oauth:** add fields to the TokenRecord and Event structs ([1449dc3](https://github.com/aurimasniekis/go-x/commit/1449dc31e987991970cdc6b55cd96dd5d89212ad))
* **auth/oauth:** add WithMetadataUserAgent and WithErrorHook ([1449dc3](https://github.com/aurimasniekis/go-x/commit/1449dc31e987991970cdc6b55cd96dd5d89212ad))
* **auth/oauth:** add WithRefreshRepeat and RefreshRepeatStore ([1449dc3](https://github.com/aurimasniekis/go-x/commit/1449dc31e987991970cdc6b55cd96dd5d89212ad))

## [0.7.2](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.7.1...auth/oauth/v0.7.2) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.7.1](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.7.0...auth/oauth/v0.7.1) (2026-12-22)


### Bug Fixes

* **auth/oauth:** refuse an expired unused code as expired, not as reuse ([#511](https://github.com/aurimasniekis/go-x/issues/511)) ([ea136ea](https://github.com/aurimasniekis/go-x/commit/ea136eaa3aedf56a4db86ad119dcace5ce18b127))

## [0.7.0](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.6.0...auth/oauth/v0.7.0) (2026-12-22)


### Features

* **auth/oauth:** own client ID format, real metadata documents and lockout control ([#503](https://github.com/aurimasniekis/go-x/issues/503)) ([3af5ed8](https://github.com/aurimasniekis/go-x/commit/3af5ed856474afe20645a70b3b97f5644f41939f))

## [0.6.0](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.5.0...auth/oauth/v0.6.0) (2026-12-22)


### Features

* **auth/oauth:** managed clients ([#493](https://github.com/aurimasniekis/go-x/issues/493)) ([c58b08d](https://github.com/aurimasniekis/go-x/commit/c58b08dfca61cc850ed0a1fcac9cf952a7a90ba1))

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.4.0...auth/oauth/v0.5.0) (2026-12-22)


### Features

* **auth/oauth:** scope choice, narrowing and grant administration ([#490](https://github.com/aurimasniekis/go-x/issues/490)) ([b41ac00](https://github.com/aurimasniekis/go-x/commit/b41ac00e141cf8b280b1c17ddce004fad7d6adab))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.3.0...auth/oauth/v0.4.0) (2026-12-22)


### Features

* **auth/oauth:** run changes in the caller's transaction ([#486](https://github.com/aurimasniekis/go-x/issues/486)) ([b3de884](https://github.com/aurimasniekis/go-x/commit/b3de884f69ca8450ef73a534ff4bf323ce468415))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.2.2...auth/oauth/v0.3.0) (2026-12-21)


### Features

* **auth/oauth:** add opt-in confidential dynamic clients and localhost redirects ([#452](https://github.com/aurimasniekis/go-x/issues/452)) ([e804567](https://github.com/aurimasniekis/go-x/commit/e8045679326333b4cdfae9c88e0e1f100b321e68))

## [0.2.2](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.2.1...auth/oauth/v0.2.2) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.2.0...auth/oauth/v0.2.1) (2026-12-14)


### Dependencies

* **auth/oauth:** bump auth/token to v0.2.0 ([#233](https://github.com/aurimasniekis/go-x/issues/233)) ([71059ca](https://github.com/aurimasniekis/go-x/commit/71059cada31320f41af5861f0909b6566f3829c9))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/auth/oauth/v0.1.0...auth/oauth/v0.2.0) (2026-12-13)


### Bug Fixes

* **auth/oauth:** refuse non-ASCII redirect hosts, bound pending requests, prune stores, honor grant_types ([#150](https://github.com/aurimasniekis/go-x/issues/150)) ([dbf46d2](https://github.com/aurimasniekis/go-x/commit/dbf46d29837f238c8803bee3b8cdf34d1ff4d30f))


### Documentation

* **auth/oauth:** document grant_types and refresh-token issuance ([#168](https://github.com/aurimasniekis/go-x/issues/168)) ([7d51a78](https://github.com/aurimasniekis/go-x/commit/7d51a78ceb72f14cc245b5214a5dd6c8d46a3470))

## 0.1.0 (2026-12-13)


### Features

* **auth/oauth:** add oauth module ([#139](https://github.com/aurimasniekis/go-x/issues/139)) ([21f5f2f](https://github.com/aurimasniekis/go-x/commit/21f5f2f6552e07b63129998a5cf3eb9d7000843f))
