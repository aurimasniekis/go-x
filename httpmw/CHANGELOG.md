# Changelog

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/httpmw/v0.2.1...httpmw/v0.3.0) (2026-12-21)


### Features

* **httpmw:** add LimitBodyFunc for a per-request body limit ([#457](https://github.com/aurimasniekis/go-x/issues/457)) ([df0a77b](https://github.com/aurimasniekis/go-x/commit/df0a77b560839f035d8a55fd36ff28521ce8d221))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/httpmw/v0.2.0...httpmw/v0.2.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/httpmw/v0.1.0...httpmw/v0.2.0) (2026-12-14)


### Features

* **httpmw:** keep sendfile, keep body-limit connection close behind wrappers, redact logged paths ([#199](https://github.com/aurimasniekis/go-x/issues/199)) ([722b6cc](https://github.com/aurimasniekis/go-x/commit/722b6cc89454f4207b4fe16900798ba32b1131a1))
* **httpmw:** read and write progress guards against slow clients ([#251](https://github.com/aurimasniekis/go-x/issues/251)) ([97e40f5](https://github.com/aurimasniekis/go-x/commit/97e40f50a3a445847b1f11dbc1e8ca116a20daad))

## 0.1.0 (2026-12-13)


### Features

* **httpmw:** add httpmw module ([#83](https://github.com/aurimasniekis/go-x/issues/83)) ([905dcb1](https://github.com/aurimasniekis/go-x/commit/905dcb134f73b6640517f1932dcb74c865cf0023))
* **httpmw:** Recover clears stale headers, AccessLog hook gets a copy, opt-in ECS keys ([#96](https://github.com/aurimasniekis/go-x/issues/96)) ([c72f5f7](https://github.com/aurimasniekis/go-x/commit/c72f5f7e0f5bcf199e7cb42450ad935f745a4682))
