# Changelog

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/httpserver/v0.2.0...httpserver/v0.3.0) (2026-12-26)


### Features

* **httpserver:** end streams when draining starts and close silent connections ([#516](https://github.com/aurimasniekis/go-x/issues/516)) ([811c93f](https://github.com/aurimasniekis/go-x/commit/811c93f20d04a10347e8b1384aaa76198a34ce9b))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/httpserver/v0.1.0...httpserver/v0.2.0) (2026-12-13)


### Features

* **httpserver:** TLS from certificate and key files with reload ([#260](https://github.com/aurimasniekis/go-x/issues/260)) ([00ff86e](https://github.com/aurimasniekis/go-x/commit/00ff86e0eaa2fc8b8dfe58f77c02541fcfcfa34c))


### Bug Fixes

* **httpserver:** document composed BaseContext and listener lifetime ([#205](https://github.com/aurimasniekis/go-x/issues/205)) ([a011e00](https://github.com/aurimasniekis/go-x/commit/a011e00406983e1a8a4d55cce963151e60197ac2))

## 0.1.0 (2026-12-13)


### Features

* **httpserver:** add httpserver module ([#84](https://github.com/aurimasniekis/go-x/issues/84)) ([614ac3e](https://github.com/aurimasniekis/go-x/commit/614ac3e43e11196aa13a50fbb6330d49181a8c91))


### Bug Fixes

* **httpserver:** compose BaseContext, scope shutdown cancel, doc fixes ([#92](https://github.com/aurimasniekis/go-x/issues/92)) ([7b5a233](https://github.com/aurimasniekis/go-x/commit/7b5a2335a6f367496aa86f1312740a109f0b9719))
* **httpserver:** report a listener close error when Shutdown beats Serve ([#133](https://github.com/aurimasniekis/go-x/issues/133)) ([7cf67a5](https://github.com/aurimasniekis/go-x/commit/7cf67a56ec6a916fe04a19715151a942b5d00fb2))
