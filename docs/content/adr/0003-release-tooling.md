---
title: "ADR 0003: Release tooling"
weight: 3
summary: "release-please in manifest mode produces per-module `<module>/vX.Y.Z` tags and a combined release pull request."
---

**Status:** Accepted, 2026-12-12

## Context

Each module needs its own SemVer releases, changelog and GitHub release,
generated from Conventional Commits. The hard requirement is the tag format
`<module>/vX.Y.Z`; any other format is invisible to the `go` command.

## Decision

Use [release-please](https://github.com/googleapis/release-please) in
manifest mode (`release-please-config.json`,
`.release-please-manifest.json`) through `googleapis/release-please-action`:

- `include-component-in-tag: true`, `tag-separator: "/"` and
  `include-v-in-tag: true` give `ulid/v0.1.0`. google-cloud-go releases its
  modules with this setup; `make structure` guards the settings.
- `separate-pull-requests: false`: one combined release pull request
  (`chore: release main`, from `group-pull-request-title-pattern`) for all
  pending modules; tags and changelogs stay per module. Originally one pull
  request per module was used so dependent modules could be released in
  order; the order is now enforced by `release-check` and `bump-sibling`
  (a dependent module is bumped only after its sibling is tagged), at the
  cost that pending modules cannot be released separately.
- `bump-minor-pre-major: true`: breaking changes before v1 bump the minor
  version.
- `initial-version: 0.1.0` for new modules.
- `gox gen` generates the `packages` list from `modules.json`.

release-please has no Go workspace awareness. The repository covers the gap
itself: `release-check` rejects unreleased sibling requirements, and
`bump-sibling` (or Dependabot) moves a dependent to a newly published
version.

Alternatives considered: semantic-release with monorepo plugins (tag
formats are harder to control), goreleaser (built for binaries), and a
hand-written release script (more code to maintain for the same result).

## Consequences

- Releasing means merging a pull request; nobody tags by hand.
- Release pull requests opened with `GITHUB_TOKEN` do not trigger CI, so the
  workflow uses a GitHub App token when one is configured.
- The squash-merge title must be a Conventional Commit; the pull request
  template and review enforce it.
