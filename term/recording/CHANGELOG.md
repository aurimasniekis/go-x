# Changelog

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/term/recording/v0.1.0...term/recording/v0.2.0) (2026-12-13)


### ⚠ BREAKING CHANGES

* **term/recording:** the default segment codec is now zstd (`.zst`) instead of gzip. Upgrade readers to this version first, or keep writing gzip with `recording.WithCodec(recording.Gzip())`.

### Features

* **term/recording:** built-in zstd codec, default for new recordings ([#117](https://github.com/aurimasniekis/go-x/issues/117)) ([621622f](https://github.com/aurimasniekis/go-x/commit/621622fc0ac67980d226792a66b719e366cbf010))

## 0.1.0 (2026-12-13)


### Features

* **term/recording:** add term/recording module ([#56](https://github.com/aurimasniekis/go-x/issues/56)) ([b09a106](https://github.com/aurimasniekis/go-x/commit/b09a106e738cf6d01c0aa2b6e0c0ed3979c667b2))
