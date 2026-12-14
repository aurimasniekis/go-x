---
name: release-module
description: Prepare, check or explain a release of a go-x module, including the order of releases between dependent modules. Use when asked to release, tag or publish a module version.
---

# Release a module

Releases are automated. Never create tags by hand.

1. Make sure releasable commits are on `main`: `feat(<module>)`,
   `fix(<module>)`, `perf`, `revert` or `deps` scoped to the module.
2. release-please opens or updates one combined pull request, `chore: release main`,
   for every module with releasable commits. Review each module's
   `CHANGELOG.md` entry and version (`v0`: breaking changes bump minor).
   CI runs `release-check` once per module the PR releases.
3. Run the readiness check locally if asked:

   ```sh
   make release-check MODULE=<module> [VERSION=X.Y.Z]
   make apidiff MODULE=<module>
   ```

4. Merging the release pull request (the maintainer does this) creates one
   tag `<module>/vX.Y.Z` per released module; the release workflow verifies
   each on proxy.golang.org. Modules cannot be released separately: the PR
   releases everything pending.

## Dependent modules

If module A needs unreleased changes in sibling B: release B first (merge the combined PR), wait for
`B/vX.Y.Z` to verify, then `make bump-sibling DEP=B MODULE=A`, commit as
`deps(A): require B vX.Y.Z` (or as part of the feature), and release A in
the next combined PR.
`release-check` fails on pseudo-versions or missing sibling tags.

Never look up a version on the proxy (`go list -m B@vX.Y.Z`, `go get`,
`bump-sibling`) before its tag exists. proxy.golang.org and sum.golang.org
cache the "unknown revision" answer for up to about 30 minutes, which delays
the release check and every dependent module. Until B is released, develop A
in workspace mode (`make work`) and bump afterwards.

To force a version, add a `Release-As: X.Y.Z` footer to a commit touching
the module; it applies to that module only, in the combined PR. To withdraw a bad version, add a `retract` directive and release
a fix (see `docs/content/docs/versioning.md`).
