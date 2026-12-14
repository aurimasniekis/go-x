---
title: Dependencies
weight: 3
summary: "Adding and upgrading third-party, sibling go-x and pinned tool dependencies."
---

## Adding a dependency

Foundation modules have none. For a feature module, the pull request that
adds a dependency explains:

1. **What it does** and which part of it the module uses.
2. **Why not the standard library**, or a few lines of our own code.
3. **Health:** maintenance activity, release cadence, open security
   advisories, license (MIT, BSD or Apache-2.0 compatible).
4. **Weight:** what it pulls in transitively (`go mod graph`), since every
   consumer of the module inherits it.

Then:

```sh
cd llm
go get example.com/dep@v1.2.3
cd ..
make tidy MODULE=llm
make check MODULE=llm
```

The `dependency-review` workflow flags vulnerable or disallowed-license
dependencies on the pull request.

## Upgrading

Dependabot opens grouped weekly pull requests for every module directory,
for the pinned tools under `scripts/tools/`, and for GitHub Actions. Review
the changelog of anything with a major or minor bump. CI runs every affected
module in both workspace and isolated modes.

To upgrade by hand:

```sh
cd llm && go get example.com/dep@latest && cd ..
make tidy check MODULE=llm
```

## Depending on another go-x module

Require a **released** version of the sibling module, never a
pseudo-version and never a `replace` directive. Local development across
modules uses the generated `go.work` (`make work`). When you need unreleased
changes from a sibling, release the sibling first and then bump the
requirement:

```sh
make bump-sibling DEP=ulid            # every module and example that requires ulid
make bump-sibling DEP=ulid MODULE=auth VERSION=v0.3.0
```

See [releasing](releasing.md#releasing-modules-that-depend-on-each-other).

## Pinned tools

Developer tools (golangci-lint, govulncheck, apidiff, actionlint, lefthook,
Hugo) are pinned with `tool` directives, each in its own module under
`scripts/tools/<tool>/`. Separate modules keep their dependency graphs from
interfering with each other under minimal version selection. Upgrade one
with:

```sh
cd scripts/tools/golangci-lint && go get -tool github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest && go mod tidy
```

`make tools` installs them into `.bin/`, and CI uses the same binaries.
