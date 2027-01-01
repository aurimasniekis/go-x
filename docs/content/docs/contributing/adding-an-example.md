---
title: Adding an example
weight: 2
summary: "Add a runnable example project under examples/ that combines several modules."
---

The [examples](../../examples/_index.md) are small, runnable projects that
show several go-x modules working together. Each one is its own Go module
at `examples/<name>`:

- It is **not a library**: it is never released or tagged, has no
  release-please entry and is not listed in `modules.json`. It exists
  because its directory does, and `make work`, `make gen`, CI and the docs
  site find it.
- Its `go.mod` requires go-x modules at **released** versions, like a real
  consumer. No `replace`, no pseudo-versions: `make structure` rejects both.
  If a module you need has no release yet, release it first.
- It may be a `main` package. Keep its logic in a function that takes its
  dependencies, and test it without network access or real services.

## Steps

1. Copy `examples/hello` to `examples/<name>`, one lowercase word for what it
   shows.
2. Edit `go.mod` (module path `github.com/aurimasniekis/go-x/examples/<name>`),
   write the code, then run `GOWORK=off go mod tidy` inside it.
3. Write the `README.md`: a title, a first paragraph that says what the
   example shows (it becomes its summary on the docs site), how to run it and
   what to copy. `make gen` publishes it under Examples.
4. Run `make fix MODULE=examples/<name>` and `make check MODULE=examples/<name>`.

## How CI treats an example

The CI plan selects an example when a file in it changed or when a module it
requires changed (directly or through other modules), or when shared tooling
changed ([which modules a pull request checks](../testing.md#which-modules-a-pull-request-checks)). It then builds, vets, lints and tests it twice: in the workspace,
where the required modules resolve to the code at HEAD, and with `GOWORK=off`,
against the released versions in its `go.mod`, which is what a reader who
copies it gets. Patch coverage and API diffs do not apply to examples.

## Keeping versions current

`make bump-sibling DEP=<module>` also updates the examples that require
`<module>` (`MODULE=examples/<name>` narrows it to one), and Dependabot's
weekly `go-x` group bumps them too. Nothing bumps an example on its own when
a module is released, so an example may lag; it never needs to chase HEAD.
