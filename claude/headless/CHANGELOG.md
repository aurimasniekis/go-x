# Changelog

## [0.5.2](https://github.com/aurimasniekis/go-x/compare/claude/headless/v0.5.1...claude/headless/v0.5.2) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.5.1](https://github.com/aurimasniekis/go-x/compare/claude/headless/v0.5.0...claude/headless/v0.5.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/claude/headless/v0.4.0...claude/headless/v0.5.0) (2026-12-14)


### Features

* **claude/headless:** add WithLaunch for claude/settings Launch ([#368](https://github.com/aurimasniekis/go-x/issues/368)) ([b50269f](https://github.com/aurimasniekis/go-x/commit/b50269fa27087e82f7f0e66901e735abc4f3d7d3))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/claude/headless/v0.3.1...claude/headless/v0.4.0) (2026-12-14)


### Features

* **claude/headless:** per-turn metrics for long-lived sessions ([#350](https://github.com/aurimasniekis/go-x/issues/350)) ([6adf309](https://github.com/aurimasniekis/go-x/commit/6adf3091dd012d96d5d2047a9c899227a69968af))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/claude/headless/v0.3.0...claude/headless/v0.3.1) (2026-12-13)


### Bug Fixes

* **claude/headless:** never block shutdown behind a stuck stdin write, recover callback panics, redact mcp-config ([#152](https://github.com/aurimasniekis/go-x/issues/152)) ([4fece23](https://github.com/aurimasniekis/go-x/commit/4fece2356e3c5df2aedff11bbe0b9b8d00c53a9d))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/claude/headless/v0.2.1...claude/headless/v0.3.0) (2026-12-13)


### Features

* **claude/headless:** re-export hook types from claude/hooks as aliases ([#134](https://github.com/aurimasniekis/go-x/issues/134)) ([75bb48f](https://github.com/aurimasniekis/go-x/commit/75bb48f30bd6a432ebf7d352bf0d336c076e12c0))


### Bug Fixes

* **claude/headless:** classify transport failures with hostexec v0.2.0 ([#49](https://github.com/aurimasniekis/go-x/issues/49)) ([c09df3b](https://github.com/aurimasniekis/go-x/commit/c09df3bcf231d07b0ed724ae60a4fec711708a5d))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/claude/headless/v0.2.0...claude/headless/v0.2.1) (2026-12-12)


### Bug Fixes

* **claude/headless:** let WithoutEnv remove inherited variables only ([#37](https://github.com/aurimasniekis/go-x/issues/37)) ([8645c56](https://github.com/aurimasniekis/go-x/commit/8645c56f81ef5e1d1fececd7c7ad95953ced6d94))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/claude/headless/v0.1.0...claude/headless/v0.2.0) (2026-12-12)


### Features

* **claude/headless:** give SDK MCP servers a handler per session ([#35](https://github.com/aurimasniekis/go-x/issues/35)) ([afb6b7c](https://github.com/aurimasniekis/go-x/commit/afb6b7c7ae4bca5a7fbd7526ba357a98355b4acc))


### Bug Fixes

* **claude/headless:** send no control request once ctx is done ([#31](https://github.com/aurimasniekis/go-x/issues/31)) ([693d5eb](https://github.com/aurimasniekis/go-x/commit/693d5eb75b963e7af61842aeefdaf1ca81df552e))

## 0.1.0 (2026-12-12)


### Features

* **claude/headless:** drive claude -p locally, over SSH and in containers ([#10](https://github.com/aurimasniekis/go-x/issues/10)) ([1ea7b79](https://github.com/aurimasniekis/go-x/commit/1ea7b79f524369898fe87e968102d886d9b1400b))


### Bug Fixes

* **claude/headless:** keep the exit reason when claude quits before reading input ([#16](https://github.com/aurimasniekis/go-x/issues/16)) ([79a0ce0](https://github.com/aurimasniekis/go-x/commit/79a0ce0b380bb4375bb3d79db14a88bf256d0e43))


### Dependencies

* **claude/headless:** require hostexec v0.1.1 ([#19](https://github.com/aurimasniekis/go-x/issues/19)) ([4e0a236](https://github.com/aurimasniekis/go-x/commit/4e0a2369d53f7bae9727b5786360a385e36326a7))
