# Changelog

## [0.7.0](https://github.com/aurimasniekis/go-x/compare/auth/session/v0.6.1...auth/session/v0.7.0) (2026-12-27)


### Features

* **auth/session:** validate a session in the caller's transaction ([#558](https://github.com/aurimasniekis/go-x/issues/558)) ([4ed54cf](https://github.com/aurimasniekis/go-x/commit/4ed54cfeaf2f2a7dc1d0eb909983874f9818f6ed))

## [0.6.1](https://github.com/aurimasniekis/go-x/compare/auth/session/v0.6.0...auth/session/v0.6.1) (2026-12-26)


### Bug Fixes

* **auth/session:** rotate must not lose a RevokeUser that runs at the same time ([#538](https://github.com/aurimasniekis/go-x/issues/538)) ([e649846](https://github.com/aurimasniekis/go-x/commit/e6498465c8f0fe1fb331b7ec2c5ffbc6a3172819))

## [0.6.0](https://github.com/aurimasniekis/go-x/compare/auth/session/v0.5.0...auth/session/v0.6.0) (2026-12-22)


### Features

* **auth/session:** keep the cookie of a rotated session and report whether a revoke ended one ([#498](https://github.com/aurimasniekis/go-x/issues/498)) ([42bdf82](https://github.com/aurimasniekis/go-x/commit/42bdf828269909b62daecd82d9a3d55d9913d05e))

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/auth/session/v0.4.0...auth/session/v0.5.0) (2026-12-22)


### Features

* **auth/session:** re-authenticate in place, validate by session ID, retain ended sessions ([#483](https://github.com/aurimasniekis/go-x/issues/483)) ([8981a2e](https://github.com/aurimasniekis/go-x/commit/8981a2e66c36a337f8519f8c9fd1dc3160b54070))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/auth/session/v0.3.0...auth/session/v0.4.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **auth/session:** the default session ID is now "ses_" followed by a lowercase ULID instead of a bare lowercase ULID. WithIDFunc still overrides it.

### Features

* **auth/session:** default session IDs to ses_ + lowercase ULID ([#413](https://github.com/aurimasniekis/go-x/issues/413)) ([a692990](https://github.com/aurimasniekis/go-x/commit/a692990526b7dec5c95ff79c590a48d9cbf9086f))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/auth/session/v0.2.0...auth/session/v0.3.0) (2026-12-14)


### Features

* **auth/session:** transactional create and rotate, revocation signal and bearer sessions ([#293](https://github.com/aurimasniekis/go-x/issues/293)) ([edf65bc](https://github.com/aurimasniekis/go-x/commit/edf65bce59807de02d2cfc0b41b293eefa9d0540))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/auth/session/v0.1.0...auth/session/v0.2.0) (2026-12-13)


### Bug Fixes

* **auth/session:** redact secrets, add CSRFFormField, index MemoryStore ([#147](https://github.com/aurimasniekis/go-x/issues/147)) ([007bf86](https://github.com/aurimasniekis/go-x/commit/007bf86074a605cd59206e97d7bab30b90e621e3))


### Documentation

* **auth/session:** document secret-safe formatting and logging ([#167](https://github.com/aurimasniekis/go-x/issues/167)) ([1f5b65c](https://github.com/aurimasniekis/go-x/commit/1f5b65c3efb6c169f0f87884f2adcda702cfc649))

## 0.1.0 (2026-12-13)


### Features

* **auth/session:** add session module ([#65](https://github.com/aurimasniekis/go-x/issues/65)) ([63fdbf0](https://github.com/aurimasniekis/go-x/commit/63fdbf03bbfdf84507d73f0be04ed6bdd67e6117))
