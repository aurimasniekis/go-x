# Changelog

## [0.11.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.10.0...auth/token/v0.11.0) (2026-12-27)


### Features

* **auth/token:** validate a token by ID in the caller's transaction ([#573](https://github.com/aurimasniekis/go-x/issues/573)) ([2285c78](https://github.com/aurimasniekis/go-x/commit/2285c785bf6af06d3a700917e02aaab569c0d4e6))

## [0.10.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.9.0...auth/token/v0.10.0) (2026-12-26)


### Features

* **auth/token:** add ValidateID, a token check by ID that records no use ([#531](https://github.com/aurimasniekis/go-x/issues/531)) ([7a4549b](https://github.com/aurimasniekis/go-x/commit/7a4549b63993656d17cb687759ac7f1de6b5cee7))

## [0.9.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.8.0...auth/token/v0.9.0) (2026-12-26)


### Features

* **auth/token:** revoke all tokens of an owner ([#518](https://github.com/aurimasniekis/go-x/issues/518)) ([57dcf46](https://github.com/aurimasniekis/go-x/commit/57dcf463244ae0c98691af8cf860bd17803168f8))

## [0.8.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.7.0...auth/token/v0.8.0) (2026-12-22)


### Features

* **auth/token:** add IssueInput.ExpiresAt and Manager.RevokeReport ([#497](https://github.com/aurimasniekis/go-x/issues/497)) ([fded59a](https://github.com/aurimasniekis/go-x/commit/fded59a5530f7320c4afa0725e2cf2becaec6e7c))

## [0.7.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.6.0...auth/token/v0.7.0) (2026-12-22)


### Features

* **auth/token:** add opt-in token format with a public identifier ([#482](https://github.com/aurimasniekis/go-x/issues/482)) ([861cff9](https://github.com/aurimasniekis/go-x/commit/861cff9e5b0c859c0d9f08e0a62d86ce6eb3810e))

## [0.6.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.5.0...auth/token/v0.6.0) (2026-12-21)


### Features

* **auth/token:** accept tokens of an application's old format ([#450](https://github.com/aurimasniekis/go-x/issues/450)) ([c88dfdc](https://github.com/aurimasniekis/go-x/commit/c88dfdc1c6c67a9622066e5ae8d0ea8e5b4f5fd1))

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.4.0...auth/token/v0.5.0) (2026-12-17)


### Features

* **auth/token:** rename a token and change its expiry ([#423](https://github.com/aurimasniekis/go-x/issues/423)) ([5d75dde](https://github.com/aurimasniekis/go-x/commit/5d75ddecf6dab74d9fc19a1ed9ebf28ea8c527f9))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.3.0...auth/token/v0.4.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **auth/token:** the default token record ID is now "tok_" followed by a lowercase ULID instead of a bare lowercase ULID. WithIDFunc still overrides it.

### Features

* **auth/token:** default token record IDs to tok_ + lowercase ULID ([#415](https://github.com/aurimasniekis/go-x/issues/415)) ([29e546a](https://github.com/aurimasniekis/go-x/commit/29e546aec21be51235cbdc1e6f92d82068c2041e))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.2.0...auth/token/v0.3.0) (2026-12-14)


### Features

* **auth/token:** transactional issue and revoke, and purpose tokens ([#292](https://github.com/aurimasniekis/go-x/issues/292)) ([3936658](https://github.com/aurimasniekis/go-x/commit/393665864b1f48f5b195c47792ed9335e4924f60))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/auth/token/v0.1.0...auth/token/v0.2.0) (2026-12-13)


### ⚠ BREAKING CHANGES

* **auth/token:** `Manager.Issue` with a `ParentID` and no `WithScopeCheck` now refuses a scope that differs from the parent's. Set `WithScopeCheck` to define narrowing, or `WithAnyChildScope()` to keep the old behaviour.

### Bug Fixes

* **auth/token:** fail closed on child scope, redact HMAC keys, fix Hint doc ([#145](https://github.com/aurimasniekis/go-x/issues/145)) ([0072f82](https://github.com/aurimasniekis/go-x/commit/0072f8270a95c4dda59135e80e83aa66809136f1))

## 0.1.0 (2026-12-13)


### Features

* **auth/token:** add token module ([#58](https://github.com/aurimasniekis/go-x/issues/58)) ([d22a92c](https://github.com/aurimasniekis/go-x/commit/d22a92cfb9bbe03a39278dc24bbc4ebc66e44531))
