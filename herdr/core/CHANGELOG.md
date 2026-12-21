# Changelog

## [0.4.1](https://github.com/aurimasniekis/go-x/compare/herdr/core/v0.4.0...herdr/core/v0.4.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/herdr/core/v0.3.0...herdr/core/v0.4.0) (2026-12-14)


### Features

* **herdr/core:** secret environment for Run that is never stored ([#358](https://github.com/aurimasniekis/go-x/issues/358)) ([c49f000](https://github.com/aurimasniekis/go-x/commit/c49f0007da9996329b252bab111d545365299650))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/herdr/core/v0.2.1...herdr/core/v0.3.0) (2026-12-14)


### Features

* **herdr/core:** isolated-home policy and documented stream overflow ([#271](https://github.com/aurimasniekis/go-x/issues/271)) ([c20e004](https://github.com/aurimasniekis/go-x/commit/c20e004322bd2382384739891152b2c233a3cfad))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/herdr/core/v0.2.0...herdr/core/v0.2.1) (2026-12-13)


### Bug Fixes

* **herdr/core:** make writes cancellable, Close race-free and bound queued frames ([#153](https://github.com/aurimasniekis/go-x/issues/153)) ([2dfe1be](https://github.com/aurimasniekis/go-x/commit/2dfe1beba45569469b0e9c90d1ac5a291d66cd98))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/herdr/core/v0.1.0...herdr/core/v0.2.0) (2026-12-13)


### Features

* **herdr/core:** add coretest fake core and mark repaints on Stream ([#60](https://github.com/aurimasniekis/go-x/issues/60)) ([6761a9c](https://github.com/aurimasniekis/go-x/commit/6761a9c732d25a934b0cbdce27be876e68ed4bdd))


### Bug Fixes

* **herdr/core:** require hostexec v0.2.0 and surface transport failures from the probe ([#48](https://github.com/aurimasniekis/go-x/issues/48)) ([8854233](https://github.com/aurimasniekis/go-x/commit/8854233c59e8a0a34cf82fdc8a2939db7038c66e))

## 0.1.0 (2026-12-12)


### Features

* **herdr/core:** client for herdr-core, locally, over SSH and in containers ([#15](https://github.com/aurimasniekis/go-x/issues/15)) ([37c805a](https://github.com/aurimasniekis/go-x/commit/37c805a2136a5ea5a55787880210926884777a7f))


### Bug Fixes

* **herdr/core:** return ErrStreamEnded and leave remote socket limits to the target ([#38](https://github.com/aurimasniekis/go-x/issues/38)) ([14e4461](https://github.com/aurimasniekis/go-x/commit/14e44612a5f2cc9f3a8fb1c4db7ec8fa4101508f))


### Dependencies

* **herdr/core:** require hostexec v0.1.1 ([#20](https://github.com/aurimasniekis/go-x/issues/20)) ([13bbfab](https://github.com/aurimasniekis/go-x/commit/13bbfab8314c7ff5c3b7d26620f418c15909a1f4))
