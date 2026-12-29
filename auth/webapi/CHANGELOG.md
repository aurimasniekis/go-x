# Changelog

## [0.10.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.9.0...auth/webapi/v0.10.0) (2026-12-28)


### Features

* **auth/webapi:** record one sign-up per account and correct audit entries and errors ([#616](https://github.com/aurimasniekis/go-x/issues/616)) ([68a7688](https://github.com/aurimasniekis/go-x/commit/68a7688c2e9dee6fb0d894d4d843cb98a9a17287))

## [0.9.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.8.4...auth/webapi/v0.9.0) (2026-12-28)


### Features

* **auth/webapi:** record audit events together with the change (WithStrictAudit) ([#609](https://github.com/aurimasniekis/go-x/issues/609)) ([496bf87](https://github.com/aurimasniekis/go-x/commit/496bf87f7a73b45f21b87f78d44eb4dc861c6d18))

## [0.8.4](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.8.3...auth/webapi/v0.8.4) (2026-12-28)


### Bug Fixes

* **auth/webapi:** do not report a logout that failed ([#607](https://github.com/aurimasniekis/go-x/issues/607)) ([b9c29f2](https://github.com/aurimasniekis/go-x/commit/b9c29f2baae7d11bd2da9d5a63e7fb572ada4df4))

## [0.8.3](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.8.2...auth/webapi/v0.8.3) (2026-12-28)


### Bug Fixes

* **auth/webapi:** finish a logout when the client disconnects ([#605](https://github.com/aurimasniekis/go-x/issues/605)) ([4eb2b14](https://github.com/aurimasniekis/go-x/commit/4eb2b147dfab8300a8e44112f56af18aa2d83059))

## [0.8.2](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.8.1...auth/webapi/v0.8.2) (2026-12-28)


### Dependencies

* **deps:** bump the go-x group across 23 directories with 27 updates ([#597](https://github.com/aurimasniekis/go-x/issues/597)) ([62d9466](https://github.com/aurimasniekis/go-x/commit/62d94663f27a424966ad0042be49fe16e6731835))

## [0.8.1](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.8.0...auth/webapi/v0.8.1) (2026-12-28)


### Bug Fixes

* **auth/webapi:** correct the SSO texts in OpenAPI() ([#590](https://github.com/aurimasniekis/go-x/issues/590)) ([fc300c6](https://github.com/aurimasniekis/go-x/commit/fc300c6bc28c0056d729f75697b84505f47d109a))

## [0.8.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.7.1...auth/webapi/v0.8.0) (2026-12-27)


### Features

* **auth/webapi:** describe operations and fields in OpenAPI() ([#588](https://github.com/aurimasniekis/go-x/issues/588)) ([20edb5c](https://github.com/aurimasniekis/go-x/commit/20edb5c879057a0f74f6162f9b78c298dc3f8c36))

## [0.7.1](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.7.0...auth/webapi/v0.7.1) (2026-12-27)


### Bug Fixes

* **auth/webapi:** audit the subject of a refused SSO sign-in ([a19287f](https://github.com/aurimasniekis/go-x/commit/a19287f917900ae320716528789544508092c7f9))
* **auth/webapi:** send single sign-on errors back to the sign-in page ([#586](https://github.com/aurimasniekis/go-x/issues/586)) ([a19287f](https://github.com/aurimasniekis/go-x/commit/a19287f917900ae320716528789544508092c7f9))

## [0.7.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.6.1...auth/webapi/v0.7.0) (2026-12-27)


### Features

* **auth/webapi:** run the change check in a user's own API token writes ([#584](https://github.com/aurimasniekis/go-x/issues/584)) ([f344722](https://github.com/aurimasniekis/go-x/commit/f34472279aabca24f7881763de63781a5f8b7894))

## [0.6.1](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.6.0...auth/webapi/v0.6.1) (2026-12-27)


### Bug Fixes

* **auth/webapi:** end the sessions of an unlinked identity when the ([6a4aad8](https://github.com/aurimasniekis/go-x/commit/6a4aad8b19021169d820b1376042782a1e96fa7d))
* **auth/webapi:** finish the grants reload after a first SSO sign-in ([#582](https://github.com/aurimasniekis/go-x/issues/582)) ([6a4aad8](https://github.com/aurimasniekis/go-x/commit/6a4aad8b19021169d820b1376042782a1e96fa7d))

## [0.6.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.5.2...auth/webapi/v0.6.0) (2026-12-27)


### Features

* **auth/webapi:** check a request's session or token inside a transaction ([#576](https://github.com/aurimasniekis/go-x/issues/576)) ([e8b1e67](https://github.com/aurimasniekis/go-x/commit/e8b1e672830b2b9ae7d09e06ef2c734065bf8df1))

## [0.5.2](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.5.1...auth/webapi/v0.5.2) (2026-12-27)


### Bug Fixes

* **auth/webapi:** require the second factor to finish a link ([#568](https://github.com/aurimasniekis/go-x/issues/568)) ([2db0dec](https://github.com/aurimasniekis/go-x/commit/2db0dec01cae0d45447fb3faaab8cd5f2da060b9))

## [0.5.1](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.5.0...auth/webapi/v0.5.1) (2026-12-27)


### Bug Fixes

* **auth/webapi:** apply one two-factor rule to account changes ([#564](https://github.com/aurimasniekis/go-x/issues/564)) ([0df7113](https://github.com/aurimasniekis/go-x/commit/0df711381424063b46aa54e701bf5fb4dc62edc8))

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.4.3...auth/webapi/v0.5.0) (2026-12-27)


### Features

* **auth/webapi:** let a user store confirm a change in its transaction ([#562](https://github.com/aurimasniekis/go-x/issues/562)) ([60acde5](https://github.com/aurimasniekis/go-x/commit/60acde5a1b75fa0d94219e071962fed17b962567))

## [0.4.3](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.4.2...auth/webapi/v0.4.3) (2026-12-27)


### Bug Fixes

* **auth/webapi:** check the session again before an account change is stored ([#552](https://github.com/aurimasniekis/go-x/issues/552)) ([399e014](https://github.com/aurimasniekis/go-x/commit/399e01476e864feff1e90bb2349444f18f5dd21a))

## [0.4.2](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.4.1...auth/webapi/v0.4.2) (2026-12-26)


### Bug Fixes

* **auth/webapi:** require auth/session v0.6.1 so a rotation keeps RevokeUser ([#546](https://github.com/aurimasniekis/go-x/issues/546)) ([cf9a16e](https://github.com/aurimasniekis/go-x/commit/cf9a16ed90393fc80838e6afa9303183e39ef240))

## [0.4.1](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.4.0...auth/webapi/v0.4.1) (2026-12-26)


### Bug Fixes

* **auth/webapi:** keep audit metadata that is already on the request ([#541](https://github.com/aurimasniekis/go-x/issues/541)) ([f0c7952](https://github.com/aurimasniekis/go-x/commit/f0c7952be7c9a72d08cdd5c196a70a72ec374f13))
* **auth/webapi:** refuse a sign-in that races with a password reset or a disable ([#537](https://github.com/aurimasniekis/go-x/issues/537)) ([1f1dda0](https://github.com/aurimasniekis/go-x/commit/1f1dda039bb60e051bd2d206558d8a31ad0dba1d))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.3.2...auth/webapi/v0.4.0) (2026-12-26)


### Features

* **auth/webapi:** describe the API, add Authenticate and end streams with the session ([#521](https://github.com/aurimasniekis/go-x/issues/521)) ([f33cf08](https://github.com/aurimasniekis/go-x/commit/f33cf08e3dc9d33be66a11ac3cb159ec22b41e78))

## [0.3.2](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.3.1...auth/webapi/v0.3.2) (2026-12-22)


### Bug Fixes

* **auth/webapi:** end unlinked SSO sessions after a provider rename or removal ([#509](https://github.com/aurimasniekis/go-x/issues/509)) ([b07a5ac](https://github.com/aurimasniekis/go-x/commit/b07a5ac5931cf6622877a77b6b67f145bfad389c))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.3.0...auth/webapi/v0.3.1) (2026-12-21)


### Dependencies

* **deps:** bump the go-x group across 37 directories with 22 updates ([#439](https://github.com/aurimasniekis/go-x/issues/439)) ([39c762e](https://github.com/aurimasniekis/go-x/commit/39c762eef3c430f5e34b16683b536e771b8acd00))
* **deps:** bump the golang-x group across 3 directories with 1 update ([#440](https://github.com/aurimasniekis/go-x/issues/440)) ([c73ddc3](https://github.com/aurimasniekis/go-x/commit/c73ddc3e0edafee292d5b916a85df7118f33c981))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.2.2...auth/webapi/v0.3.0) (2026-12-17)


### Features

* **auth/webapi:** SSO paths per flow, problem responses on link start, next in body, provider ID on sessions ([#428](https://github.com/aurimasniekis/go-x/issues/428)) ([28b95e0](https://github.com/aurimasniekis/go-x/commit/28b95e0d27f93de9ca8d18d0074c3d388f8e5d48))

## [0.2.2](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.2.1...auth/webapi/v0.2.2) (2026-12-15)


### Bug Fixes

* **auth/webapi:** report a canceled or timed-out request as such, not as a 500 ([#418](https://github.com/aurimasniekis/go-x/issues/418)) ([d74205e](https://github.com/aurimasniekis/go-x/commit/d74205e521bcf26b8cd3ba315057d80e50080436))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.2.0...auth/webapi/v0.2.1) (2026-12-14)


### Bug Fixes

* **auth/webapi:** send each SSO provider its own redirect URI ([#380](https://github.com/aurimasniekis/go-x/issues/380)) ([981f7f2](https://github.com/aurimasniekis/go-x/commit/981f7f2fa5f339c57fdf724cb70beda21ae4ad7f))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/auth/webapi/v0.1.0...auth/webapi/v0.2.0) (2026-12-14)


### Features

* **auth/webapi:** link and unlink SSO identities for the signed-in user ([#375](https://github.com/aurimasniekis/go-x/issues/375)) ([be1e6d4](https://github.com/aurimasniekis/go-x/commit/be1e6d441c5e21abce7d024fce77b18db0a9ab8a))

## 0.1.0 (2026-12-14)


### Features

* **auth/webapi:** add auth/webapi module ([#371](https://github.com/aurimasniekis/go-x/issues/371)) ([8476784](https://github.com/aurimasniekis/go-x/commit/8476784fd04245fefc819547cf361d906c34e69f))
