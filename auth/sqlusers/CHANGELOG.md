# Changelog

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlusers/v0.4.1...auth/sqlusers/v0.5.0) (2026-12-29)


### Features

* **auth/sqlusers:** create accounts disabled, count revoked tokens and read an account in a transaction ([#624](https://github.com/aurimasniekis/go-x/issues/624)) ([ca1ca0e](https://github.com/aurimasniekis/go-x/commit/ca1ca0eeb11294349ada45b83b944fece25a58bc))

## [0.4.1](https://github.com/aurimasniekis/go-x/compare/auth/sqlusers/v0.4.0...auth/sqlusers/v0.4.1) (2026-12-28)


### Bug Fixes

* **auth/sqlusers:** record one sign-up when first SSO sign-ins race ([#619](https://github.com/aurimasniekis/go-x/issues/619)) ([7962174](https://github.com/aurimasniekis/go-x/commit/7962174aeb53f50c43e2d603fe2083e5d44831c8))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlusers/v0.3.1...auth/sqlusers/v0.4.0) (2026-12-28)


### Features

* **auth/sqlusers:** store the audit event of auth/webapi with the change ([#611](https://github.com/aurimasniekis/go-x/issues/611)) ([9ca6a70](https://github.com/aurimasniekis/go-x/commit/9ca6a70b626354a34f3e63986050b1502e2980ed))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/auth/sqlusers/v0.3.0...auth/sqlusers/v0.3.1) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlusers/v0.2.1...auth/sqlusers/v0.3.0) (2026-12-27)


### ⚠ BREAKING CHANGES

* **auth/sqlusers:** ResetTwoFactor now ends the account's sessions also when there is no second factor to reset, and records account.sessions_ended. When one request makes two writes and the first ends the caller's own session, the second is refused: make both changes in one Update, or do the other write first. Sessions and API tokens must be in the same database as the accounts, or writes of a signed-in caller fail.

### Features

* **auth/sqlusers:** confirm the caller in every Service write ([#578](https://github.com/aurimasniekis/go-x/issues/578)) ([3e29f19](https://github.com/aurimasniekis/go-x/commit/3e29f19471d3cddb106a19b60b7b8fcc3f73acd5))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/auth/sqlusers/v0.2.0...auth/sqlusers/v0.2.1) (2026-12-27)


### Bug Fixes

* **auth/sqlusers:** confirm the session in the transaction of an account change ([#566](https://github.com/aurimasniekis/go-x/issues/566)) ([4a9f279](https://github.com/aurimasniekis/go-x/commit/4a9f279ef448317dd9515a8a201e025f7b5e47fc))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlusers/v0.1.1...auth/sqlusers/v0.2.0) (2026-12-26)


### ⚠ BREAKING CHANGES

* **auth/sqlusers:** (*sqlusers.Service).ResetTwoFactor is now variadic (opts ...ResetOption). Calls compile and behave as before. Code that uses the method as a value or in an interface with the old signature func(context.Context, string) (Account, error) must add ...sqlusers.ResetOption or wrap the call in a function.

### Features

* **auth/sqlusers:** end all access with a password or two-factor reset ([#549](https://github.com/aurimasniekis/go-x/issues/549)) ([37c6357](https://github.com/aurimasniekis/go-x/commit/37c6357a60d270b92a35c06d988fba997101b7bc))

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/auth/sqlusers/v0.1.0...auth/sqlusers/v0.1.1) (2026-12-26)


### Bug Fixes

* **auth/sqlusers:** require auth/session v0.6.1 and auth/webapi v0.4.1 ([#547](https://github.com/aurimasniekis/go-x/issues/547)) ([b77a1fa](https://github.com/aurimasniekis/go-x/commit/b77a1fa53bbca782db3b22dac8678b4de248cdf9))

## 0.1.0 (2026-12-26)


### Features

* **auth/sqlusers:** add auth/sqlusers module ([#535](https://github.com/aurimasniekis/go-x/issues/535)) ([5519f94](https://github.com/aurimasniekis/go-x/commit/5519f948eeb975f2605fc674f0bc3b9019fbc017))
* **auth/sqlusers:** record a change in its own transaction ([#543](https://github.com/aurimasniekis/go-x/issues/543)) ([7f63dca](https://github.com/aurimasniekis/go-x/commit/7f63dca0041fc338f019a98db63548937adddfa3))
