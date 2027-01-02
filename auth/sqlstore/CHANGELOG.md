# Changelog

## [0.10.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.9.4...auth/sqlstore/v0.10.0) (2027-01-02)


### ⚠ BREAKING CHANGES

* **auth/sqlstore:** the OAuth token table has five new columns and an index. Everyone who stores OAuth data has to migrate, with oauth.WithRefreshRepeat off too: stop every process, run the SQL in the README under "Migrating the OAuth tables (repeated refresh tokens)", then start the new version.

### Features

* **auth/sqlstore:** store repeated refresh tokens ([e4f4e8c](https://github.com/aurimasniekis/go-x/commit/e4f4e8cef64cdcd72d8e2db710760bd8dbd62e18))

## [0.9.4](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.9.3...auth/sqlstore/v0.9.4) (2026-12-28)


### Bug Fixes

* **auth/sqlstore:** do not repeat the session list after a retried read ([#614](https://github.com/aurimasniekis/go-x/issues/614)) ([64800ef](https://github.com/aurimasniekis/go-x/commit/64800ef49cfad75da537b64a902524201043bb1a))

## [0.9.3](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.9.2...auth/sqlstore/v0.9.3) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.9.2](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.9.1...auth/sqlstore/v0.9.2) (2026-12-22)


### Bug Fixes

* **auth/sqlstore:** try OAuth last-use writes once ([#507](https://github.com/aurimasniekis/go-x/issues/507)) ([8681961](https://github.com/aurimasniekis/go-x/commit/8681961c36aa4a98c3b0a077914c75a17e003029))

## [0.9.1](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.9.0...auth/sqlstore/v0.9.1) (2026-12-22)


### Bug Fixes

* **auth/sqlstore:** try last-use writes once ([#505](https://github.com/aurimasniekis/go-x/issues/505)) ([52e55ac](https://github.com/aurimasniekis/go-x/commit/52e55ac1ce51fb344efa9db5bb0ae0028bcbd770))

## [0.9.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.8.0...auth/sqlstore/v0.9.0) (2026-12-22)


### Features

* **auth/sqlstore:** implement session and token revoke reports ([#501](https://github.com/aurimasniekis/go-x/issues/501)) ([f7792df](https://github.com/aurimasniekis/go-x/commit/f7792df6870f13644c2dbfbe416b7491ab6966b2))

## [0.8.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.7.0...auth/sqlstore/v0.8.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **auth/sqlstore:** the auth_oauth_clients, auth_oauth_grants and auth_oauth_tokens tables have new columns. Stop every process that uses the database, run the migration SQL below (with custom table names, use yours), then start the new version; neither version accepts the other's tables.

### Features

* **auth/sqlstore:** managed clients, client scopes and grant details ([#496](https://github.com/aurimasniekis/go-x/issues/496)) ([f296f30](https://github.com/aurimasniekis/go-x/commit/f296f3099301b8a9b98e05adca3726cfff0bc40e))

## [0.7.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.6.0...auth/sqlstore/v0.7.0) (2026-12-22)


### Features

* **auth/sqlstore:** OAuth store in the caller's transaction ([#491](https://github.com/aurimasniekis/go-x/issues/491)) ([eae284a](https://github.com/aurimasniekis/go-x/commit/eae284a40ce4d9914d6a6c5d28d0f7b1f85c70a1))

## [0.6.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.5.0...auth/sqlstore/v0.6.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **auth/sqlstore:** the API token table gets a nullable public_id column with a unique index, and Install and Verify fail with sqlitedb.ErrSchemaMismatch on a table without it. Applications using the token store run this once before upgrading (with other table names, use yours and name the index <table>_public_id):

### Features

* **auth/sqlstore:** store token public IDs and support session reauth, ID lookup and retention ([#488](https://github.com/aurimasniekis/go-x/issues/488)) ([5d4fe22](https://github.com/aurimasniekis/go-x/commit/5d4fe22d3031793231dbef7941afc57139894f4b))

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.4.0...auth/sqlstore/v0.5.0) (2026-12-22)


### Features

* **auth/sqlstore:** choose stores for Schema, Install and Verify ([#485](https://github.com/aurimasniekis/go-x/issues/485)) ([b777c94](https://github.com/aurimasniekis/go-x/commit/b777c949cb33460aaad2aae1067182f067263908))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.3.1...auth/sqlstore/v0.4.0) (2026-12-22)


### Features

* **auth/sqlstore:** add a SQLite oauth.Store for auth/oauth ([#461](https://github.com/aurimasniekis/go-x/issues/461)) ([ccb614a](https://github.com/aurimasniekis/go-x/commit/ccb614a01d468b4082a047a305cc5ae41d8f9eea))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.3.0...auth/sqlstore/v0.3.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.2.0...auth/sqlstore/v0.3.0) (2026-12-17)


### Features

* **auth/sqlstore:** update token name and expiry in place ([#427](https://github.com/aurimasniekis/go-x/issues/427)) ([22d85c9](https://github.com/aurimasniekis/go-x/commit/22d85c94b79bfd1f1565d2a3b760e3a5a0d77010))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/auth/sqlstore/v0.1.0...auth/sqlstore/v0.2.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **auth/sqlstore:** the default table names, the time columns and their unit, and the ID format helpers change. To migrate an existing database created by the previous version (default names), run once before starting the new version:

### Features

* **auth/sqlstore:** auth_ table names, millisecond *_at columns, STRICT, Verify ([#405](https://github.com/aurimasniekis/go-x/issues/405)) ([66121e1](https://github.com/aurimasniekis/go-x/commit/66121e1d641378edb6254429a8e68f94406024ff))

## 0.1.0 (2026-12-14)


### Features

* **auth/sqlstore:** add auth/sqlstore module ([#370](https://github.com/aurimasniekis/go-x/issues/370)) ([75968e5](https://github.com/aurimasniekis/go-x/commit/75968e5a61529559132b8f7e93a6d24386a7adcd))
