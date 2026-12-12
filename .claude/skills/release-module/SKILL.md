---
name: release-module
description: Prepare, check or explain a release of a go-x module, including the order of releases between dependent modules. Use when asked to release, tag or publish a module version.
---

# Release a module

Releases are automated. Never create tags by hand.

1. Make sure releasable commits are on `main`: `feat(<module>)`,
   `fix(<module>)`, `perf`, `revert` or `deps` scoped to the module.
2. release-please opens `chore(<module>): release X.Y.Z`. Review the
   `CHANGELOG.md` entry and the version (`v0`: breaking changes bump minor).
3. Run the readiness check locally if asked:

   ```sh
   make release-check MODULE=<module> [VERSION=X.Y.Z]
   make apidiff MODULE=<module>
   ```

4. Merging the release pull request (the maintainer does this) creates the
   tag `<module>/vX.Y.Z`; the release workflow verifies it on
   proxy.golang.org.

## Dependent modules

If module A needs unreleased changes in sibling B: release B first, wait for
`B/vX.Y.Z` to verify, then `make bump-sibling DEP=B MODULE=A`, commit as
`deps(A): require B vX.Y.Z` (or as part of the feature), and release A.
`release-check` fails on pseudo-versions or missing sibling tags.

To force a version, add a `Release-As: X.Y.Z` footer to a commit touching
the module. To withdraw a bad version, add a `retract` directive and release
a fix (see `docs/content/docs/versioning.md`).
