---
name: breaking-change
description: Make, mark and ship a breaking API change in a go-x module, including deprecations and new major versions. Use when a change removes or changes exported API or a stored schema, table name, unit or format, or apidiff reports an incompatible change.
---

# Breaking change

1. Confirm it is breaking: `make apidiff MODULE=<module>`. Prefer a
   compatible alternative (a new function, an option) if one exists.
   A change to a stored schema, table name or stored unit/format (for
   example µs to ms) is breaking even when the Go API is unchanged: an
   existing database stops working. apidiff cannot see it; mark it yourself.
2. Prefer deprecation first: keep the old API with a
   `// Deprecated: Use X instead.` paragraph for at least one minor release.
3. Check the module's version (`.release-please-manifest.json`):
   - **v0.x:** allowed in a minor release. Title the commit
     `feat(<module>)!: ...` and explain the migration in the body or a
     `BREAKING CHANGE:` footer. For a stored-data change the footer gives
     the SQL that migrates an existing database (`ALTER TABLE ... RENAME
     TO ...`, `UPDATE t SET at = at / 1000`, copy into a new `STRICT`
     table). The PR body carries it, as it becomes the squash commit.
   - **v1+:** needs a new major version:
     1. change the module path in `<module>/go.mod` to
        `github.com/aurimasniekis/go-x/<module>/vN`;
     2. update every import of the module, inside it and in sibling modules;
     3. commit as `feat(<module>)!: ...` with `BREAKING CHANGE:` and
        `Release-As: N.0.0` footers;
     4. run `make gen check`.
4. Renames that settle repo conventions (`WithNow` to `WithClock`, a shared
   `Option` split into per-type options, `Run` names for conformance
   suites) belong in a breaking release: keep the old name as an alias or
   deprecated wrapper until then.
5. Update the module README, examples and docs for the new API.
6. Dependent sibling modules move to the new version only after it is
   released (see the release-module skill).
