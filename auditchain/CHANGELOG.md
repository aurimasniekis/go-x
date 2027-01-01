# Changelog

## [0.11.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.10.0...auditchain/v0.11.0) (2027-01-01)


### Features

* **auditchain:** tell a repeated event from a reused event ID ([#658](https://github.com/aurimasniekis/go-x/issues/658)) ([478cb31](https://github.com/aurimasniekis/go-x/commit/478cb31be59796c95c338a7bc9a4e34e9473a356))

## [0.10.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.9.1...auditchain/v0.10.0) (2027-01-01)


### Features

* **auditchain:** tell a duplicate event apart from other constraint errors ([#643](https://github.com/aurimasniekis/go-x/issues/643)) ([b1ce9a6](https://github.com/aurimasniekis/go-x/commit/b1ce9a6be2c41ba894fcc3b1cde5f84145107d20))

## [0.9.1](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.9.0...auditchain/v0.9.1) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.9.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.8.0...auditchain/v0.9.0) (2026-12-27)


### Features

* **auditchain:** report how many bytes a prune removed ([#580](https://github.com/aurimasniekis/go-x/issues/580)) ([62b4f20](https://github.com/aurimasniekis/go-x/commit/62b4f20da5141680c11a9936d599b31b958e4b8e))

## [0.8.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.7.0...auditchain/v0.8.0) (2026-12-27)


### Features

* **auditchain:** add Store.PruneChecked, a check in each batch of Prune ([#570](https://github.com/aurimasniekis/go-x/issues/570)) ([8f549e9](https://github.com/aurimasniekis/go-x/commit/8f549e99f279e03a2ac371b28575421a47793969))

## [0.7.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.6.0...auditchain/v0.7.0) (2026-12-26)


### Features

* **auditchain:** add Store.Size, the whole log measured like PrunePreview ([#544](https://github.com/aurimasniekis/go-x/issues/544)) ([0d36e19](https://github.com/aurimasniekis/go-x/commit/0d36e19617686807528a4da61be78068e60b1291))

## [0.6.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.5.0...auditchain/v0.6.0) (2026-12-26)


### Features

* **auditchain:** add Store.PrunePreview ([#519](https://github.com/aurimasniekis/go-x/issues/519)) ([23b4cb8](https://github.com/aurimasniekis/go-x/commit/23b4cb83dd00629bb2712289d5eb83a6675ef0ed))

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.4.0...auditchain/v0.5.0) (2026-12-22)


### Features

* **auditchain:** add WithUseNumber and fix doubled results after a busy retry ([#494](https://github.com/aurimasniekis/go-x/issues/494)) ([107f271](https://github.com/aurimasniekis/go-x/commit/107f271d430f605977a4c2b93da0105b77f302a1))


### Bug Fixes

* **auditchain:** build Verify, Query and List results afresh on each ([107f271](https://github.com/aurimasniekis/go-x/commit/107f271d430f605977a4c2b93da0105b77f302a1))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.3.0...auditchain/v0.4.0) (2026-12-22)


### Features

* **auditchain:** filter by action prefix and channel ([#481](https://github.com/aurimasniekis/go-x/issues/481)) ([5f39e00](https://github.com/aurimasniekis/go-x/commit/5f39e00ed10454d70ebb8852c7032d01a6a99355))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.2.0...auditchain/v0.3.0) (2026-12-17)


### Features

* **auditchain:** paged list with cursor and filters ([#431](https://github.com/aurimasniekis/go-x/issues/431)) ([f7bbec8](https://github.com/aurimasniekis/go-x/commit/f7bbec80faa393eba9efe5db7c80ada5b93744ed))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/auditchain/v0.1.0...auditchain/v0.2.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **auditchain:** tables are renamed, STRICT and in milliseconds; the hash covers the time, so existing chains do not verify after conversion and event IDs now default to `evt_<ulid>`. Migrate by archiving the old chain, the new version starts a new one:

### Features

* **auditchain:** audit_ tables, STRICT, millisecond times, Install/Verify, evt_ IDs ([#410](https://github.com/aurimasniekis/go-x/issues/410)) ([e15576f](https://github.com/aurimasniekis/go-x/commit/e15576fefb1527a7c27a0c2e32b55a27b1085809))

## 0.1.0 (2026-12-14)


### Features

* **auditchain:** add tamper-evident audit log store module ([#316](https://github.com/aurimasniekis/go-x/issues/316)) ([ce6ba47](https://github.com/aurimasniekis/go-x/commit/ce6ba4775455f281b0e4f7df00ee2bb9416bd239))


### Bug Fixes

* **auditchain:** reserve the audit.pruned action ([#323](https://github.com/aurimasniekis/go-x/issues/323)) ([c3019b2](https://github.com/aurimasniekis/go-x/commit/c3019b28d77a5e520875fc2ab5be49d80bfca94f))
