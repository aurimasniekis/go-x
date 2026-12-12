---
title: Versioning and stability
weight: 4
summary: "SemVer per module, v0 and v1 promises, deprecation, v2+ module paths and retracting versions."
---

## Semantic versioning per module

Every module follows [Semantic Versioning](https://semver.org) on its own.
Tags carry the module directory as a prefix, which is the format the `go`
command requires for modules in subdirectories:

```text
ulid/v0.1.0
llm/v0.3.1
llm/v2.0.0
```

Releases are automated from [Conventional Commits](https://www.conventionalcommits.org)
with the module as the scope (`feat(ulid): ...`, `fix(llm): ...`). See
[releasing](contributing/releasing.md).

## v0: the API may change

A module starts at `v0.1.0`. While the major version is 0:

- a minor release (`v0.3.0` to `v0.4.0`) may contain breaking changes, which
  the changelog lists first;
- a patch release (`v0.3.0` to `v0.3.1`) contains only fixes and compatible
  changes.

Pin a minor version if you cannot absorb breaking changes, and read the
changelog before upgrading.

## v1: the compatibility promise

From `v1.0.0` on, a module keeps its exported API backward compatible for
the whole major version, following the
[Go 1 compatibility](https://go.dev/doc/go1compat) spirit:

- no removed or renamed exported identifiers;
- no changed signatures, including added parameters or return values;
- no changed behaviour that callers can reasonably rely on, except to fix
  bugs.

The promise excludes `internal/` packages, API documented as experimental,
and behaviour documented as unspecified. CI enforces the API part with
[apidiff](https://pkg.go.dev/golang.org/x/exp/cmd/apidiff): a pull request
that breaks the API of a v1+ module fails unless it is explicitly marked as
breaking and ships as a new major version.

A module should reach v1 once its API has been used in at least one real
program and has not needed a breaking change for a while.

## Deprecation

1. Add a `// Deprecated: Use X instead.` paragraph to the identifier's doc
   comment. pkg.go.dev, `staticcheck` and editors pick it up.
2. Keep the deprecated API working: for at least one minor release before
   v1, and until the next major version from v1 on.
3. Remove it in a later minor release (v0) or the next major version (v1+),
   and list the removal under breaking changes in the changelog.

## Major versions (v2 and later)

Go treats `example.com/m` and `example.com/m/v2` as different modules. A new
major version of module `llm` therefore:

1. changes the module path in `llm/go.mod` to
   `github.com/aurimasniekis/go-x/llm/v2`, and every internal import with it;
2. lives in the same `llm/` directory (the major branch is the tag, not a
   copy), so `v1` fixes are released from a maintenance branch if needed;
3. gets tags `llm/v2.0.0`, `llm/v2.1.0`, ... (the tag prefix stays the
   directory, and the major version is part of the semver);
4. is released with a `feat(llm)!:` commit or a `BREAKING CHANGE:` footer,
   plus a `Release-As: 2.0.0` footer so release-please picks the right
   version.

Consumers then import `github.com/aurimasniekis/go-x/llm/v2`. Both majors
can be used in the same program. Repository tooling (`modules.json`,
`release-check`, `release-verify`) computes the `/vN` import path from the
version.

## Retracting a bad version

If a release is broken (wrong code, accidental API, security issue), do not
delete or move its tag: the module proxy and checksum database have already
recorded it. Retract it instead:

1. Add a `retract` directive with a reason to the module's `go.mod`:

   ```go
   retract v0.4.0 // Panics on empty input; use v0.4.1.
   ```

2. Release a new version that contains the directive (usually the fix, for
   example `v0.4.1`).

`go get` then skips the retracted version, and `go list -m -retracted` shows
it with the reason. To retract the latest version without a fix, release a
patch version that retracts both itself and the bad version:
`retract [v0.4.0, v0.4.1]`.
