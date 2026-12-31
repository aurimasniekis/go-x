# Changelog

## [0.6.1](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.6.0...mcpserver/v0.6.1) (2026-12-31)


### Bug Fixes

* **mcpserver:** do not build an input schema for excluded operations ([#628](https://github.com/aurimasniekis/go-x/issues/628)) ([af084ab](https://github.com/aurimasniekis/go-x/commit/af084abdcce6201551c90d5f9cfd10b651e97071))

## [0.6.0](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.5.0...mcpserver/v0.6.0) (2026-12-26)


### Features

* **mcpserver:** add a permission filter and end listen requests on drain ([#522](https://github.com/aurimasniekis/go-x/issues/522)) ([c2dfa7c](https://github.com/aurimasniekis/go-x/commit/c2dfa7c30fcbe499a9edfc05677d3c9dd4a1a858))

## [0.5.0](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.4.1...mcpserver/v0.5.0) (2026-12-22)


### Features

* **mcpserver:** add option to disable cross-origin protection ([#479](https://github.com/aurimasniekis/go-x/issues/479)) ([f453ffa](https://github.com/aurimasniekis/go-x/commit/f453ffae7daaf1098de1db1ea17ada0af1f3e8e4))

## [0.4.1](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.4.0...mcpserver/v0.4.1) (2026-12-22)


### Bug Fixes

* **mcpserver:** recover request hook panics in InProcess and log panic stacks ([#477](https://github.com/aurimasniekis/go-x/issues/477)) ([b222fe4](https://github.com/aurimasniekis/go-x/commit/b222fe41cab62faaafe88e8c735f570477380a47))

## [0.4.0](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.3.1...mcpserver/v0.4.0) (2026-12-21)


### Features

* **mcpserver:** add a default If-Match and a configurable permission extension ([#459](https://github.com/aurimasniekis/go-x/issues/459)) ([b71ec2e](https://github.com/aurimasniekis/go-x/commit/b71ec2e35c95868837600fb4d986ae31956ee6d8))

## [0.3.1](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.3.0...mcpserver/v0.3.1) (2026-12-21)


### Dependencies

* **deps:** bump the golang-x group across 3 directories with 1 update ([#440](https://github.com/aurimasniekis/go-x/issues/440)) ([c73ddc3](https://github.com/aurimasniekis/go-x/commit/c73ddc3e0edafee292d5b916a85df7118f33c981))

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.2.0...mcpserver/v0.3.0) (2026-12-21)


### Features

* **mcpserver:** flatten object request bodies into top-level tool arguments ([#438](https://github.com/aurimasniekis/go-x/issues/438)) ([5297ccc](https://github.com/aurimasniekis/go-x/commit/5297ccc281399735f3585c4d88676c96d3994db5))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.1.1...mcpserver/v0.2.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **mcpserver:** `mcpserver.Class` is now a string type, not an int. Replace `Class(0)` / `c != 0` with `Class("")` / `c != ""`; do not persist or compare the old numeric values (the predefined constants keep their names and now serialise as "read", "write", "destructive").

### Features

* **mcpserver:** open tool classes, approval hook, per-principal tool filter and protocol floor ([#258](https://github.com/aurimasniekis/go-x/issues/258)) ([b692420](https://github.com/aurimasniekis/go-x/commit/b6924204601796d69f54a6381c36c3135ceae6d3))

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/mcpserver/v0.1.0...mcpserver/v0.1.1) (2026-12-13)


### Bug Fixes

* **mcpserver:** keep request URLs out of errors and harden resource reads ([#146](https://github.com/aurimasniekis/go-x/issues/146)) ([eb33cc8](https://github.com/aurimasniekis/go-x/commit/eb33cc8ab7cdc0c538d5b83ed3329b80723a2753))

## 0.1.0 (2026-12-13)


### Features

* **mcpserver:** add mcpserver module ([#68](https://github.com/aurimasniekis/go-x/issues/68)) ([14dda6d](https://github.com/aurimasniekis/go-x/commit/14dda6d7ec008beeb42131e227b09e8d85428105))


### Bug Fixes

* **mcpserver:** refuse TE, Upgrade, Keep-Alive, Proxy-Connection and Trailer header arguments ([#88](https://github.com/aurimasniekis/go-x/issues/88)) ([36534c3](https://github.com/aurimasniekis/go-x/commit/36534c3fd62c46fe88bb2dd59a40c3d805e014fd))
