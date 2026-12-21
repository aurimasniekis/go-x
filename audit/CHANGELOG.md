# Changelog

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/audit/v0.3.0...audit/v0.3.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/audit/v0.2.0...audit/v0.3.0) (2026-12-14)


### Features

* **audit:** transactional sink and actor attributes ([#289](https://github.com/aurimasniekis/go-x/issues/289)) ([00ff47c](https://github.com/aurimasniekis/go-x/commit/00ff47c6dd9afc7fe0ed8f7d6cadf3b2fe6f745b))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/audit/v0.1.0...audit/v0.2.0) (2026-12-13)


### ⚠ BREAKING CHANGES

* **audit:** oversized details are replaced by `{"_audit_truncated": N}` instead of `{"truncated":true,"bytes":N}`, and details with the key `_audit_truncated` are rejected with `ErrInvalidEvent`. Readers of the old marker must check for `audit.TruncatedKey`.

### Bug Fixes

* **audit:** cap text fields and make the truncation marker unambiguous ([#195](https://github.com/aurimasniekis/go-x/issues/195)) ([808b346](https://github.com/aurimasniekis/go-x/commit/808b3469247180c7e98b426f81d6ff37f2fd6f51))

## 0.1.0 (2026-12-13)


### Features

* **audit:** add audit module ([#104](https://github.com/aurimasniekis/go-x/issues/104)) ([b30ce59](https://github.com/aurimasniekis/go-x/commit/b30ce59207c7e1ce9587b0298851ae13d1233f47))


### Bug Fixes

* **audit:** keep recording after client cancel, deep-copy nested details ([#114](https://github.com/aurimasniekis/go-x/issues/114)) ([b955ec7](https://github.com/aurimasniekis/go-x/commit/b955ec77d27c2995c839acfa1ab8eb77cdf8298c))
