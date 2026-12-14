# claude/dist

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/claude/dist.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/dist)

Resolve, download, verify, cache, hold and garbage-collect Claude Code release binaries, with a fake release host for tests.

A `Manager` follows the release channels (`latest`, `stable`) to an exact version, downloads the platform binary, checks
its size and SHA-256 against the release manifest, and keeps it in a read-only cache directory under a file lock. A
launch `Acquire`s a version, which holds it against `GC` and re-hashes the binary only when its stat fingerprint
changed. The module depends only on the standard library and the `clock` and `backoff` modules.

## Install

```sh
go get github.com/aurimasniekis/go-x/claude/dist@latest
```

## Usage

```go
m, err := dist.New("/var/lib/app/claude-code") // absolute; created 0700
if err != nil {
    return err
}
defer m.Close()

res, release, err := m.Acquire(ctx, dist.Request{Target: dist.ChannelStable})
if err != nil {
    return err
}
defer release() // after the run is recorded where GC's inUse callback can see it
fmt.Println(res.Version, res.Path) // run res.Path
```

Keep the cache tidy and warm in the background:

```go
go m.Run(ctx, dist.ChannelLatest, dist.ChannelStable) // prefetch targets until ctx ends
removed, err := m.GC(ctx, pinnedVersions, inUse)      // never removes pinned, in-use or held versions
```

Tests use [disttest](disttest/), a fake TLS release host; no test contacts the real one.

## Guides

- [Install and verify](docs/install.md): how a version is downloaded, verified and stored, and what is refused.
- [Launching and garbage collection](docs/launch.md): channels, Acquire, fallbacks, holds, GC and the tamper policy.
- [Testing with disttest](docs/testing.md): the fake release host.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
