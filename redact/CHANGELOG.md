# Changelog

## [0.1.2](https://github.com/aurimasniekis/go-x/compare/redact/v0.1.1...redact/v0.1.2) (2026-12-14)


### Bug Fixes

* **redact:** make TestTextLinearTime immune to GC and background CPU ([#337](https://github.com/aurimasniekis/go-x/issues/337)) ([e22a125](https://github.com/aurimasniekis/go-x/commit/e22a125b5e870d4f5c0172d4dbdbe19cc2f0241d))

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/redact/v0.1.0...redact/v0.1.1) (2026-12-14)


### Bug Fixes

* **redact:** make TestTextLinearTime robust on loaded CI runners ([#328](https://github.com/aurimasniekis/go-x/issues/328)) ([ada69d9](https://github.com/aurimasniekis/go-x/commit/ada69d9b7f20fa6f398413edfd03c7a332ea6bac))
* **redact:** walk structured values in ReplaceAttr and stop calling String methods ([#216](https://github.com/aurimasniekis/go-x/issues/216)) ([66cfc14](https://github.com/aurimasniekis/go-x/commit/66cfc14bda80dbd5aeaab76aabdc2b96b7b02f56))

## 0.1.0 (2026-12-13)


### Features

* **redact:** add redact module ([#81](https://github.com/aurimasniekis/go-x/issues/81)) ([7362706](https://github.com/aurimasniekis/go-x/commit/73627064dae2b80c049cd992009ef0812a51569c))


### Bug Fixes

* **redact:** mask escaped quotes at any depth, keep empty values and document Secret comparability ([#101](https://github.com/aurimasniekis/go-x/issues/101)) ([278fad0](https://github.com/aurimasniekis/go-x/commit/278fad0787607a58bb1761cd40d7d9fbaf32aec5))
