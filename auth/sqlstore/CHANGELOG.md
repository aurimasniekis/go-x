# Changelog

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.1.0...auth/sqlstore/v0.2.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **auth/sqlstore:** the default table names, the time columns and their unit, and the ID format helpers change. To migrate an existing database created by the previous version (default names), run once before starting the new version:

### Features

* **auth/sqlstore:** auth_ table names, millisecond *_at columns, STRICT, Verify ([#405](https://github.com/aurimasniekis/go-x/issues/405)) ([66121e1](https://github.com/aurimasniekis/go-x/commit/66121e1d641378edb6254429a8e68f94406024ff))

## 0.1.0 (2026-12-14)


### Features

* **auth/sqlstore:** add auth/sqlstore module ([#370](https://github.com/aurimasniekis/go-x/issues/370)) ([75968e5](https://github.com/aurimasniekis/go-x/commit/75968e5a61529559132b8f7e93a6d24386a7adcd))
