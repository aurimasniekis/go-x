---
title: "ADR 0005: Documentation site generator"
weight: 5
---

**Status:** Accepted, 2026-12-12

## Context

pkg.go.dev is the API reference. The repository also needs a small site for
guides, the module index and these records, deployed to GitHub Pages and
built on every pull request so broken links fail early.

## Decision

Use [Hugo](https://gohugo.io) with the [Hextra](https://github.com/imfing/hextra)
theme:

- Hugo is a single Go binary, pinned like the other tools (ADR 0004), so
  the docs build needs no Node or Python toolchain.
- Hextra is actively maintained, needs no extended Hugo build or npm, and
  provides search, dark mode and docs navigation. It is imported as a Hugo
  module pinned in `docs/go.mod`.
- A strict link render hook (`docs/layouts/_markup/render-link.html`) turns
  unresolvable internal links into warnings, and `hugo --panicOnWarning`
  turns warnings into failures.
- Module pages and the module index are generated from `modules.json` and
  each module's README by `gox gen`.

Alternatives considered: MkDocs with Material (needs a Python toolchain in
every environment that builds the docs) and Docusaurus (needs Node and
React for a small static site).

## Consequences

- `make docs-serve` and `make docs-build` work with Go alone.
- Theme upgrades arrive as Dependabot pull requests against `docs/go.mod`.
