# Changelog

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/objstore/v0.1.0...objstore/v0.1.1) (2026-12-14)


### Bug Fixes

* **objstore:** make Local.Put safe against concurrent Delete pruning ([#361](https://github.com/aurimasniekis/go-x/issues/361)) ([b6e4bf4](https://github.com/aurimasniekis/go-x/commit/b6e4bf4d9452042b8e31added023d45a9f1b5290))

## 0.1.0 (2026-12-14)


### Features

* **objstore:** add blob store interface with local and S3 backends ([#322](https://github.com/aurimasniekis/go-x/issues/322)) ([8362fe8](https://github.com/aurimasniekis/go-x/commit/8362fe874cad0b716f1c11905a71ba1336aa89f3))


### Bug Fixes

* **objstore:** confine the Local backend with os.Root ([#327](https://github.com/aurimasniekis/go-x/issues/327)) ([d8357e5](https://github.com/aurimasniekis/go-x/commit/d8357e5872d057813917153ce96cd701cdcab1e2))
