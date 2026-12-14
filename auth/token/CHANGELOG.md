# Changelog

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
