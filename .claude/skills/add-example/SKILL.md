---
name: add-example
description: Add a runnable example project under examples/ that combines several go-x modules. Use when asked for an example, preset or sample project showing modules working together.
---

# Add an example

Examples live in `examples/<name>`, one Go module each (`github.com/aurimasniekis/go-x/examples/<name>`).
They are consumers, not libraries: never released, tagged or listed in
`modules.json`, and exempt from the tiers. They exist because their directory
does; `make work`, `make gen`, CI and the docs site pick them up.

1. Pick a name: one lowercase word for what it shows (`authstack`), not a
   grab-bag name (`demo` is fine, `common` is not). Only its own directory:
   examples never import each other.
2. Create `examples/<name>/` with `go.mod`, `main.go` (or packages),
   tests, and `README.md`. Copy `examples/hello` as the template. The README
   starts with `# <name>` and a first paragraph saying what the example
   shows (it is the one-line summary on the docs site), then how to run it
   and what to copy. Relative links in it are rewritten to GitHub.
3. `go.mod`: module path `github.com/aurimasniekis/go-x/examples/<name>`,
   the `go` line of `modules.json`, no `toolchain`, no `replace`. Require the
   go-x modules you import at **released** versions only (never a
   pseudo-version). If a module you need is unreleased, release it first;
   the example comes after. Write `go.mod` by hand, then:

   ```sh
   (cd examples/<name> && GOWORK=off go mod tidy)
   ```

4. Keep it runnable and tested: logic in a `run(ctx, ...)` function that
   takes its dependencies, tests with no network, sleeps or real services
   (in-memory or temporary SQLite databases), no secrets in the repository.
5. `make fix MODULE=examples/<name>` then `make check MODULE=examples/<name>`
   (build, vet, lint, tests in workspace and `MODE=isolated`). Run
   `make structure gen-check` as well. `make gen` writes its docs page.
6. Commit as `docs(examples): ...` (or `feat(examples): ...`; examples never
   trigger a release). Versions of go-x modules in examples are bumped
   with `make bump-sibling DEP=<module>` (it includes examples) or by
   dependabot's weekly `go-x` group.
