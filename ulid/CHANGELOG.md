# Changelog

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/ulid/v0.2.0...ulid/v0.3.0) (2026-12-13)


### Features

* **ulid:** runtime string prefixes ([#257](https://github.com/aurimasniekis/go-x/issues/257)) ([e64942f](https://github.com/aurimasniekis/go-x/commit/e64942f3d1dcc125c17781b2015137a23b1235e6))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/ulid/v0.1.1...ulid/v0.2.0) (2026-12-13)


### ⚠ BREAKING CHANGES

* **ulid:** ParseID, MustParseID, ID.UnmarshalText, ID.UnmarshalJSON and ID.Scan reject text whose ULID is all zeros with an error wrapping the new ErrZeroID. Empty text and NULL still yield the zero ID. Use SplitID to parse such text without the check.

### Bug Fixes

* **ulid:** refuse the zero ID in ParseID and make the Generator window LRU ([#177](https://github.com/aurimasniekis/go-x/issues/177)) ([6a33c2f](https://github.com/aurimasniekis/go-x/commit/6a33c2ffc0d83415510ab492c9cc49be2f6b6bb2))

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/ulid/v0.1.0...ulid/v0.1.1) (2026-12-12)


### Bug Fixes

* **ulid:** clearer length errors for binary scans and missing separators ([#39](https://github.com/aurimasniekis/go-x/issues/39)) ([037d735](https://github.com/aurimasniekis/go-x/commit/037d73534a7fadb826cbd12ccde8f0a206c58d75))

## 0.1.0 (2026-12-12)


### Features

* **ulid:** add ULID generation, parsing and typed prefixed IDs ([3c5fa1c](https://github.com/aurimasniekis/go-x/commit/3c5fa1c0abfae404114f5ef49b6acd386387c642))
