# Changelog

## [0.3.3](https://github.com/aurimasniekis/go-x/compare/gateway/core/v0.3.2...gateway/core/v0.3.3) (2027-01-02)


### Bug Fixes

* **gateway/core:** close a connection whose reads a cut has failed ([c2efde0](https://github.com/aurimasniekis/go-x/commit/c2efde097b1457fa8ed8dcd1b626c21331013333))
* **gateway/core:** end a whole response without waiting for the upstream ([c2efde0](https://github.com/aurimasniekis/go-x/commit/c2efde097b1457fa8ed8dcd1b626c21331013333))
* **gateway/core:** keep the connection after a cut with a peeked body ([c2efde0](https://github.com/aurimasniekis/go-x/commit/c2efde097b1457fa8ed8dcd1b626c21331013333))
* **gateway/core:** record a completed response as ended, not cancelled ([c2efde0](https://github.com/aurimasniekis/go-x/commit/c2efde097b1457fa8ed8dcd1b626c21331013333))
* **gateway/core:** record a failed flush of bodiless responses as cut ([c2efde0](https://github.com/aurimasniekis/go-x/commit/c2efde097b1457fa8ed8dcd1b626c21331013333))
* **gateway/core:** record how a request really ended ([#709](https://github.com/aurimasniekis/go-x/issues/709)) ([c2efde0](https://github.com/aurimasniekis/go-x/commit/c2efde097b1457fa8ed8dcd1b626c21331013333))
* **gateway/core:** set no read deadline once a request has been read ([c2efde0](https://github.com/aurimasniekis/go-x/commit/c2efde097b1457fa8ed8dcd1b626c21331013333))

## [0.3.2](https://github.com/aurimasniekis/go-x/compare/gateway/core/v0.3.1...gateway/core/v0.3.2) (2027-01-02)


### Bug Fixes

* **gateway/core:** use the shorter of the gateway's and the Verdict's revalidation interval ([#682](https://github.com/aurimasniekis/go-x/issues/682)) ([0084d40](https://github.com/aurimasniekis/go-x/commit/0084d4059d79a22c0eb9eeba19d0cbd7ce9985f9))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/gateway/core/v0.3.0...gateway/core/v0.3.1) (2027-01-02)


### Bug Fixes

* **gateway/core:** record a cut flow with the cause of the cut ([#679](https://github.com/aurimasniekis/go-x/issues/679)) ([c785630](https://github.com/aurimasniekis/go-x/commit/c7856300ea57cf75b6d0fda2185299960cfb65c6))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/gateway/core/v0.2.0...gateway/core/v0.3.0) (2027-01-02)


### Features

* **gateway/core:** service endpoints, header transforms, response limits ([#675](https://github.com/aurimasniekis/go-x/issues/675)) ([ef415cc](https://github.com/aurimasniekis/go-x/commit/ef415ccc6b4c7241f32fe7dbb4a3a59b02068373))


### Bug Fixes

* **gateway/core:** a cut WebSocket or tunnel no longer ends like a finished connection ([#675](https://github.com/aurimasniekis/go-x/issues/675)) ([ef415cc](https://github.com/aurimasniekis/go-x/commit/ef415ccc6b4c7241f32fe7dbb4a3a59b02068373))
* **gateway/core:** a Resolver that panics or exits fails the request instead of ending the process ([#675](https://github.com/aurimasniekis/go-x/issues/675)) ([ef415cc](https://github.com/aurimasniekis/go-x/commit/ef415ccc6b4c7241f32fe7dbb4a3a59b02068373))
* **gateway/core:** remove X-Original-URI, X-Original-Method, X-Original-Host and X-HTTP-Path-Override from requests ([#675](https://github.com/aurimasniekis/go-x/issues/675)) ([ef415cc](https://github.com/aurimasniekis/go-x/commit/ef415ccc6b4c7241f32fe7dbb4a3a59b02068373))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/gateway/core/v0.1.0...gateway/core/v0.2.0) (2027-01-01)


### Features

* **gateway/core:** transparent and forward listeners, WebSocket, CutWhere ([#654](https://github.com/aurimasniekis/go-x/issues/654)) ([c696cea](https://github.com/aurimasniekis/go-x/commit/c696cea54865bd05a2cd63bbecb59b6b8f80c36a))

## 0.1.0 (2027-01-01)


### Features

* **gateway/core:** add gateway/core module ([#635](https://github.com/aurimasniekis/go-x/issues/635)) ([18ffe71](https://github.com/aurimasniekis/go-x/commit/18ffe719aafa27799e78c8808ec791af1b6a14a5))
