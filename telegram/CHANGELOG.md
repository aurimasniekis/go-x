# Changelog

## [0.4.1](https://github.com/aurimasniekis/go-x/compare/telegram/v0.4.0...telegram/v0.4.1) (2026-12-14)


### Bug Fixes

* **telegram:** deprecate module in favour of telegram/bot ([#343](https://github.com/aurimasniekis/go-x/issues/343)) ([36639d9](https://github.com/aurimasniekis/go-x/commit/36639d9c919190dddf63cac3a89378ff898e5ed5))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/telegram/v0.3.0...telegram/v0.4.0) (2026-12-14)


### Features

* **telegram:** add sendqueue flood-control send queue package ([#319](https://github.com/aurimasniekis/go-x/issues/319)) ([434e4aa](https://github.com/aurimasniekis/go-x/commit/434e4aaf9fa11150428f07ba130ff301a4d64fc4))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/telegram/v0.2.0...telegram/v0.3.0) (2026-12-14)


### Features

* **telegram:** add telegramtest fake Bot API server package ([#306](https://github.com/aurimasniekis/go-x/issues/306)) ([b83546d](https://github.com/aurimasniekis/go-x/commit/b83546d0a596bcad9bff66ed83f9dc8ade41c923))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/telegram/v0.1.1...telegram/v0.2.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **telegram:** `SendMessageParams.ReplyMarkup` is now the `ReplyMarkup` interface instead of `*InlineKeyboardMarkup`; assigning `&InlineKeyboardMarkup{...}` still works, code that reads the field as `*InlineKeyboardMarkup` must type-assert it.

### Features

* **telegram:** missing types, reply-markup interface, typed methods, forum topics and multipart uploads ([#250](https://github.com/aurimasniekis/go-x/issues/250)) ([a8ccbe1](https://github.com/aurimasniekis/go-x/commit/a8ccbe17f5fa657fe39321617186603ccd018503))

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/telegram/v0.1.0...telegram/v0.1.1) (2026-12-13)


### Bug Fixes

* **telegram:** saturate retry_after, round long-poll timeout up, correct error docs ([#188](https://github.com/aurimasniekis/go-x/issues/188)) ([8fe9640](https://github.com/aurimasniekis/go-x/commit/8fe964086f2f9560eb42b63648ebfb7140ac7f39))

## 0.1.0 (2026-12-13)


### Features

* **telegram:** add telegram module ([#90](https://github.com/aurimasniekis/go-x/issues/90)) ([3ce12b3](https://github.com/aurimasniekis/go-x/commit/3ce12b3aa2acacaad91883c78050a6c327784a85))


### Bug Fixes

* **telegram:** keep the token behind a pointer, make LogValue nil-safe, fix docs ([#103](https://github.com/aurimasniekis/go-x/issues/103)) ([80d0019](https://github.com/aurimasniekis/go-x/commit/80d001998a2514d3a4b4588e8bba4891acc8b97b))
