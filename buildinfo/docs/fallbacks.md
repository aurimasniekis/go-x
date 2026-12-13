---
title: Where the values come from
weight: 20
summary: "What the Go build info records for go build, go install, go run, tests and container builds, how Read uses it, and how to make sure release binaries report a commit and date."
---

[`Read`](../buildinfo.go) uses the values `main` passes in and fills each
empty one from the build info the Go toolchain embeds in every module-aware
binary, read with `runtime/debug.ReadBuildInfo`. What that build info holds
depends on how the binary was built.

## What each build records

| Build | Main module version | `vcs.revision`, `vcs.time`, `vcs.modified` |
| ----- | ------------------- | ------------------------------------------ |
| `go build` in a Git checkout | derived from tags (Go 1.24+): `v1.2.3` on a tag, a pseudo-version such as `v1.2.4-0.20260102030405-0123456789ab` after it, with `+dirty` for a modified tree; `(devel)` without tags | yes |
| `go install example.com/tool@v1.2.3` | `v1.2.3` | no |
| `go build -buildvcs=false` | `(devel)` | no |
| `go build` without `.git` or without the `git` binary (common in container builds) | `(devel)` | no |
| `go run` and `go test` | `(devel)` | no |

`Read` never reports `(devel)`: a version that stays unknown becomes
`buildinfo.DevVersion` (`dev`).

## How Read fills each field

- **Name**: the last element of the main package path. `example.com/app/cmd/tool`
  gives `tool`; a major version suffix is skipped, so `example.com/tool/v2`
  gives `tool`, as `go install` names the binary. `go run main.go` builds
  the package `command-line-arguments`, which gives an empty name.
- **Version**: the main module version, unless it is `(devel)`.
- **Commit**: `vcs.revision`.
- **Date**: `vcs.time`, the commit time in RFC 3339 and UTC, not the build
  time. It is taken only when the reported commit is `vcs.revision`. If you
  pass a commit of your own that differs from the build info, the date
  belongs to another commit, so `Read` leaves it blank: pass `date` too.
- **Modified**: `vcs.modified`, but only when `vcs.revision` is the commit
  `Read` reports. If you pass a commit of your own that differs from the
  build info, `Read` cannot know whether that tree was modified and
  reports `false`.
- **GoVersion** and **Platform** always come from the running binary.

Passed values are never checked or rewritten: a date passed as
`2026-01-02` is reported as `2026-01-02`.

## Make release binaries complete

To report a commit and date for every release:

- build inside the checkout with the `git` binary available and without
  `-buildvcs=false`; or
- pass `commit` and `date` with `-ldflags "-X main.commit=... -X main.date=..."`,
  which is the only option for container builds that copy sources without
  `.git`.

In a Dockerfile, pass the values as build arguments:

```dockerfile
ARG VERSION COMMIT DATE
RUN go build -ldflags "-X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" -o /out/tool ./cmd/tool
```

## Versions of linked modules

`ModuleVersion(path)` looks the module up in the build info:

| Case | Result |
| ---- | ------ |
| a normal dependency | its version, such as `v1.4.0` |
| replaced by another module version | the replacement's version |
| replaced by a local directory | `""` |
| the main module | its version, or `""` for `(devel)` |
| not linked, or no build info | `""` |

The path is a module path, not a package path: use `example.com/sdk`, not
`example.com/sdk/client`.
