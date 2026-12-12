---
title: Getting started
weight: 1
summary: "Install a go-x module with go get; Go version and stability expectations."
---

## Install a module

Every directory at the top of the repository is a separate Go module. Add the
ones you need:

```sh
go get github.com/aurimasniekis/go-x/ulid@latest
```

Modules are versioned independently: upgrading one never forces an upgrade of
another unless it depends on it. Tags look like `ulid/v0.1.0`, and `go get`
understands them.

## Go version

Modules support the latest stable Go release. Each `go.mod` declares the
oldest patch release of that minor version (for example `go 1.27.0`), so any
patch release of the current Go version works.

## Stability

Modules start at `v0.x`, where minor releases may change the API. Each
release is described in the module's `CHANGELOG.md`, and breaking changes are
listed first. A module that reaches `v1.0.0` keeps its API compatible until a
new major version. See [versioning and stability](versioning.md).

## Reporting problems

Open an issue on GitHub. Report security vulnerabilities privately, as
described in the repository's `SECURITY.md`.
