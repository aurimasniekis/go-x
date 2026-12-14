---
title: Install and verify
weight: 10
summary: "How Ensure downloads, verifies and stores a version, which failures it reports, and the cache directory rules."
---

## Open a cache

```go
m, err := dist.New(dir,
    dist.WithKeep(3),                      // GC keeps the newest 3 besides protected versions
    dist.WithRefresh(15*time.Minute),      // how long a channel pointer is memoised
    dist.WithLogger(slog.Default()),
)
```

`dir` must be absolute. It is created with mode 0700; an existing directory must be a real directory (no symbolic
link) owned by the current user and writable by nobody else, or `New` fails. Bad option values, a relative `dir` or an
unsupported platform fail with `ErrInvalidOption`. Close the manager with `Close` when done.

The default host is `dist.DefaultBaseURL`. `WithBaseURL` accepts an https URL without credentials, a query or a
fragment; redirects are followed only to https on the same host. `WithPlatform` overrides the detected platform
(`linux-x64`, `linux-arm64`, their `-musl` variants, `darwin-x64`, `darwin-arm64`).

## What Ensure does

```go
inst, err := m.Ensure(ctx, "2.1.322")
```

1. Fetches `{base}/{version}/manifest.json` and requires its `version` to equal the request.
2. Streams `{base}/{version}/{platform}/claude` through SHA-256 into a private temporary directory with a hard size cap
   (the manifest's size).
3. Only when size and checksum match: makes the binary executable (0555), writes the manifest and `verified.json`
   (0400), makes the directory read-only (0500) and renames it to `<dir>/<version>`.

Nothing partial is ever executable. Concurrent `Ensure` calls in one process share one download, and a `flock` on
`<dir>/.<version>.lock` keeps other processes on the same directory from installing or removing the same version at the
same time. The download runs on the manager's own context, so a caller that gives up does not abort it for the others.

URLs and paths are built only from a validated `X.Y.Z` version and the platform, never from response text.

## Errors

| Error | Meaning |
| ----- | ------- |
| `ErrInvalidVersion` | Not a strict `X.Y.Z`, an unknown channel, or a pointer that is not a version |
| `ErrNotFound` | The host has no such version, or no build for this platform |
| `ErrVerify` | Manifest or binary refused: wrong version, bad checksum, size mismatch, other binary name, not JSON |
| `ErrNoVersion` | A launch found nothing to run (see [launching](launch.md)) |
| `ErrInvalidOption` | `New` got an invalid argument |

A refused download leaves no directory behind. The verification is checksum-only: the manifest's signature is not
checked.

## Re-check what is cached

`Verify(ctx, versions...)` re-hashes cached versions against their `verified.json` and removes a damaged one (an
`ErrVerify` problem) so the next `Ensure` downloads it again; a check cut short by `ctx` keeps the version.
`Clean` removes leftovers of interrupted installs and removals.
