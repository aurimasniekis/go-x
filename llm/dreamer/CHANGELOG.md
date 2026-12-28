# Changelog

## [0.3.2](https://github.com/aurimasniekis/go-x/compare/llm/dreamer/v0.3.1...llm/dreamer/v0.3.2) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/llm/dreamer/v0.3.0...llm/dreamer/v0.3.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/llm/dreamer/v0.2.1...llm/dreamer/v0.3.0) (2026-12-15)


### Features

* **llm/dreamer:** keep evidence when every op is refused, allow links between new notes, disable auto memory ([#411](https://github.com/aurimasniekis/go-x/issues/411)) ([dac2ebf](https://github.com/aurimasniekis/go-x/commit/dac2ebf9ce737e21856e77704567e088718e3a03))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/llm/dreamer/v0.2.0...llm/dreamer/v0.2.1) (2026-12-14)


### Bug Fixes

* **llm/dreamer:** build against llm/memory v0.3.0 ([#394](https://github.com/aurimasniekis/go-x/issues/394)) ([69c7a55](https://github.com/aurimasniekis/go-x/commit/69c7a55bb999fcf9c4e4d19f7780d16b76f0bceb))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/llm/dreamer/v0.1.0...llm/dreamer/v0.2.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **llm/dreamer:** llm/dreamer needs a store created with memory.WithRejectStale. Accept returns ErrStale instead of merging edits to the same note into a conflict sibling. Proposal.Siblings is deprecated (always empty) and Input.Conflicts lists only conflict siblings written by merging stores.

### Features

* **llm/dreamer:** use llm/memory strict mode with a retry loop ([#383](https://github.com/aurimasniekis/go-x/issues/383)) ([b37cf8e](https://github.com/aurimasniekis/go-x/commit/b37cf8e6b75ef31cbf0398f928e04ed6dc68fb88))

## 0.1.0 (2026-12-14)


### Features

* **llm/dreamer:** add llm/dreamer module ([#363](https://github.com/aurimasniekis/go-x/issues/363)) ([d7c7eea](https://github.com/aurimasniekis/go-x/commit/d7c7eea10035367cd122515902fbfb162c7be4c4))
