# Changelog

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/term/recording/v0.3.0...term/recording/v0.3.1) (2026-12-21)


### Dependencies

* **deps:** bump the other group across 6 directories with 4 updates ([#445](https://github.com/aurimasniekis/go-x/issues/445)) ([66f0352](https://github.com/aurimasniekis/go-x/commit/66f03526aecb99ee9d525ed4a79a461fc0aea55b))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/term/recording/v0.2.0...term/recording/v0.3.0) (2026-12-13)


### Features

* **term/recording:** read and write custom segment suffixes and read segments through an opener ([#218](https://github.com/aurimasniekis/go-x/issues/218)) ([f8f75e3](https://github.com/aurimasniekis/go-x/commit/f8f75e39205bf6072cb0317276ce555cc53ec1f5))


### Bug Fixes

* **term/recording:** reject oversized records, keep a buffered close at the quota, count all records in Tail ([#148](https://github.com/aurimasniekis/go-x/issues/148)) ([b96dcbc](https://github.com/aurimasniekis/go-x/commit/b96dcbc05b5fa17ffd93969ffbb27b00422d7964))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/term/recording/v0.1.0...term/recording/v0.2.0) (2026-12-13)


### ⚠ BREAKING CHANGES

* **term/recording:** the default segment codec is now zstd (`.zst`) instead of gzip. Upgrade readers to this version first, or keep writing gzip with `recording.WithCodec(recording.Gzip())`.

### Features

* **term/recording:** built-in zstd codec, default for new recordings ([#117](https://github.com/aurimasniekis/go-x/issues/117)) ([621622f](https://github.com/aurimasniekis/go-x/commit/621622fc0ac67980d226792a66b719e366cbf010))

## 0.1.0 (2026-12-13)


### Features

* **term/recording:** add term/recording module ([#56](https://github.com/aurimasniekis/go-x/issues/56)) ([b09a106](https://github.com/aurimasniekis/go-x/commit/b09a106e738cf6d01c0aa2b6e0c0ed3979c667b2))
