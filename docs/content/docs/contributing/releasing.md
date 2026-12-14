---
title: Releasing
weight: 2
summary: "release-please flow, tag format, release order between dependent modules, forcing and retracting versions."
---

Releases are automated with
[release-please](https://github.com/googleapis/release-please) in manifest
mode. Nobody creates tags by hand.

## How a release happens

1. Pull requests are squash-merged with a Conventional Commit title scoped
   to the module: `feat(ulid): ...`, `fix(ulid): ...`. A breaking change adds
   `!` (`feat(ulid)!: ...`) or a `BREAKING CHANGE:` footer.
2. On every push to `main`, the `release` workflow runs release-please. For
   the modules with releasable commits since their last tag, it opens or
   updates one combined release pull request, titled `chore: release main`,
   on the branch `release-please--branches--main`. It updates each released
   module's `CHANGELOG.md` and `.release-please-manifest.json`; the pull
   request body lists the modules and their changelog entries.
3. CI on the release pull request also runs `make release-check MODULE=<m>`
   for every module whose version in the manifest changed (for example
   `ulid`).
   It requires a clean tree, no `replace` directives, sibling requirements on
   released versions only, a tidy `go.mod`, build, vet, race tests and lint
   with `GOWORK=off`, an API diff that matches the version bump, and a
   changelog entry.
4. Merging the release pull request makes release-please create one tag
   (`ulid/v0.2.0`) and one GitHub release per released module. Tags and
   changelogs stay per module; only the pull request is shared. All pending
   modules are released together: there is no way to hold one back.
5. The workflow then runs `gox release-verify --tag ulid/v0.2.0,...`, which
   fetches the version through `proxy.golang.org` and `sum.golang.org` (with
   retries) and checks that it resolves. Fetching it through the proxy also
   prompts pkg.go.dev to index it within minutes.

Which commits count: `feat` (minor), `fix`, `perf`, `revert` and `deps`
(patch), and anything marked breaking. Before v1 a breaking change bumps the
minor version. Commits of type `docs`, `test`, `ci`, `chore`, `build`,
`refactor` and `style` appear in no changelog and release nothing on their
own.

## Tag format

The `go` command finds versions of a module in a subdirectory only through
tags prefixed with that directory: `ulid/v0.2.0`. The release-please config
sets `include-component-in-tag`, `tag-separator: "/"` and `include-v-in-tag`
to produce exactly that. `make structure` fails if those settings change.
google-cloud-go uses the same setup for its many modules.

## First release of a new module

Nothing special: after the module's first `feat(<module>): ...` commit
lands, release-please proposes `0.1.0` (the configured `initial-version`).
Review the generated changelog, wait for `release-check`, merge.

## Releasing modules that depend on each other

When module `auth` needs unreleased changes from `ulid`:

1. Merge the `ulid` change. Merge the combined release pull request that
   releases `ulid`; wait for the release workflow to tag and verify `ulid/v0.3.0`.
2. Bump `auth` to the published version in its own pull request:

   ```sh
   make bump-sibling DEP=ulid MODULE=auth
   ```

   Title it `deps(auth): require ulid v0.3.0`, or `feat(auth): ...` if it
   ships the feature that needed the new `ulid`. Dependabot also opens these
   bumps on its weekly run.
3. Merge it; release-please then adds the `auth` release to the next
   combined release pull request.

`release-check` for `auth` fails while `auth/go.mod` points at a
pseudo-version of unreleased `ulid` code or at a missing tag. It also notes
when `ulid` has unreleased commits, so you can decide whether `auth` needs
them. In workspace mode everything builds together at HEAD; isolated mode
(`GOWORK=off`) catches a module that only works with unreleased siblings.

## Releasing a new major version

See [versioning: major versions](../versioning.md#major-versions-v2-and-later).
In short: change the module path to `.../<module>/vN`, update the imports,
land it as `feat(<module>)!: ...` with a `Release-As: N.0.0` footer, and
release as usual (the footer only affects that module in the combined
pull request). apidiff skips the comparison because the module path
changed.

## Forcing a version

Add a `Release-As: 0.5.0` footer to a commit that touches the module.

## Retracting a version

See [versioning: retracting a bad version](../versioning.md#retracting-a-bad-version).
Never delete or move a published tag.

## Local dry run

```sh
make release-check MODULE=ulid VERSION=0.2.0
make apidiff MODULE=ulid
```
