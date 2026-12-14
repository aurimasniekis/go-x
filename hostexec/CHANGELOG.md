# Changelog

## [0.3.0](https://github.com/aurimasniekis/go-x/compare/hostexec/v0.2.1...hostexec/v0.3.0) (2026-12-14)


### Features

* **hostexec:** parent-death signal for local processes ([#264](https://github.com/aurimasniekis/go-x/issues/264)) ([63672a1](https://github.com/aurimasniekis/go-x/commit/63672a101b8adb90d247212382166f80f37046b2))

## [0.2.1](https://github.com/aurimasniekis/go-x/compare/hostexec/v0.2.0...hostexec/v0.2.1) (2026-12-13)


### Bug Fixes

* **hostexec:** kill started program on cancel, reject hostile WriteFS names and shell builtins ([#149](https://github.com/aurimasniekis/go-x/issues/149)) ([4ccb210](https://github.com/aurimasniekis/go-x/commit/4ccb210ed8d99ec85d3ee41fbc1983eef23d677a))

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/hostexec/v0.1.1...hostexec/v0.2.0) (2026-12-12)


### ⚠ BREAKING CHANGES

* **hostexec:** errors.As(err, &*hostexec.ExitError) no longer matches a *hostexec.TransportError: TransportError.Unwrap hides the ssh or engine client's own exit status. Check for *TransportError (connection, authentication, missing client) before *ExitError (the program's exit), and read TransportError.Err for the client's error.

### Bug Fixes

* **hostexec:** classify transport failures reliably and fix container and permission errors ([#44](https://github.com/aurimasniekis/go-x/issues/44)) ([458a368](https://github.com/aurimasniekis/go-x/commit/458a368c0e28ed27d9fc21f0b40fd3c64114ab84))

## [0.1.1](https://github.com/aurimasniekis/go-x/compare/hostexec/v0.1.0...hostexec/v0.1.1) (2026-12-12)


### Bug Fixes

* **hostexec:** join output copiers and cancel signals before returning ([#11](https://github.com/aurimasniekis/go-x/issues/11)) ([4d0225e](https://github.com/aurimasniekis/go-x/commit/4d0225e15d88b69d8a630be59a64cb427c4eb27f))

## 0.1.0 (2026-12-12)


### Features

* **hostexec:** run programs and files locally, over SSH and in containers ([#5](https://github.com/aurimasniekis/go-x/issues/5)) ([f006ceb](https://github.com/aurimasniekis/go-x/commit/f006ceb6aaf0d4cdecc734cc9387fefefac31b16))
