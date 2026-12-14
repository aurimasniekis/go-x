---
name: manage-dependency
description: Add, upgrade or remove a third-party or sibling dependency in a go-x module, or upgrade a pinned tool. Use when asked to add a library, bump a dependency or update tools.
---

# Manage a dependency

## Third-party dependency (feature modules only)

1. Check the module's tier in `modules.json`. Foundation modules take no
   third-party dependencies (other foundation siblings are allowed, see
   below); stop and say so. Prefer the shared `backoff`, `clock`, `apperr`
   and `redact` modules over a new library or a hand-rolled copy.
2. Prepare the justification for the pull request: what it does, why the
   standard library is not enough, maintenance health and license, and what
   it pulls in (`go mod graph`).
3. Add it and tidy:

   ```sh
   (cd <module> && go get <path>@<version>)
   make tidy check MODULE=<module>
   ```

4. Commit as `feat(<module>): ...` or `deps(<module>): ...`.

## Sibling go-x module

Require a released version only, never a pseudo-version or `replace`:

```sh
make bump-sibling DEP=<sibling> MODULE=<module> [VERSION=vX.Y.Z]
```

`make bump-sibling DEP=<sibling>` without `MODULE` also bumps the examples under `examples/` that use it (`MODULE=examples/<name>` targets one).

A foundation module may require other foundation siblings. If the sibling is a feature module and `<module>` is too, add the sibling to
`<module>`'s `allow` list in `modules.json`. Then `make check`.

## Pinned tool

Each tool has its own module in `scripts/tools/<tool>/`:

```sh
cd scripts/tools/<tool> && go get -tool <tool-package>@<version> && go mod tidy
make tools scripts-check
```

Commit as `build: update <tool> to <version>`.
