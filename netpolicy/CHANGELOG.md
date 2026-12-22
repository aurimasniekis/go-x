# Changelog

## [0.3.2](https://github.com/aurimasniekis/go-x/compare/netpolicy/v0.3.1...netpolicy/v0.3.2) (2026-12-22)


### Bug Fixes

* **netpolicy:** require every NAT64 local-use candidate in PrivatePrefixes ([#475](https://github.com/aurimasniekis/go-x/issues/475)) ([b77abf9](https://github.com/aurimasniekis/go-x/commit/b77abf9f0b5d9e16b30fd4530941c50540b60970))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/netpolicy/v0.3.0...netpolicy/v0.3.1) (2026-12-22)


### Bug Fixes

* **netpolicy:** check the IPv4 address embedded in Teredo addresses ([#462](https://github.com/aurimasniekis/go-x/issues/462)) ([052e4ff](https://github.com/aurimasniekis/go-x/commit/052e4ffa2b3ee89ae778b3c1594328192358892f))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/netpolicy/v0.2.0...netpolicy/v0.3.0) (2026-12-21)


### Features

* **netpolicy:** add Policy.PrivatePrefixes, a scoped AllowPrivate ([#453](https://github.com/aurimasniekis/go-x/issues/453)) ([b3476e4](https://github.com/aurimasniekis/go-x/commit/b3476e414e87452157862955447440f897c3c976))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/netpolicy/v0.1.0...netpolicy/v0.2.0) (2026-12-13)


### Features

* **netpolicy:** expose the guarded transport, add a streaming client and a trusted-endpoint profile ([#240](https://github.com/aurimasniekis/go-x/issues/240)) ([28025e8](https://github.com/aurimasniekis/go-x/commit/28025e88d45b433633ba700dd32b04fa5918bba0))


### Bug Fixes

* **netpolicy:** refuse non-ASCII host names in SameSite ([#189](https://github.com/aurimasniekis/go-x/issues/189)) ([2d423c7](https://github.com/aurimasniekis/go-x/commit/2d423c751ee6642d78ff048040bb7eef08582ab6))

## 0.1.0 (2026-12-13)


### Features

* **netpolicy:** add netpolicy module ([#57](https://github.com/aurimasniekis/go-x/issues/57)) ([899d1fb](https://github.com/aurimasniekis/go-x/commit/899d1fb6665ac1cb35874bcb52d470c3e1848ad7))


### Bug Fixes

* **netpolicy:** classify NAT64 local-use prefix by its embedded IPv4 ([#66](https://github.com/aurimasniekis/go-x/issues/66)) ([a535dda](https://github.com/aurimasniekis/go-x/commit/a535dda235c6124893839a14ce24b2174d8c3aed))
