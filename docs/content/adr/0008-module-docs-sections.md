---
title: "ADR 0008: Module docs sections"
weight: 8
summary: "Each module gets a docs section: its README as the overview, guides from the module's docs directory and an examples page generated from its Example functions."
---

**Status:** Accepted, 2026-12-12

## Context

ADR 0005 generated one docs page per module from its README, so the site
repeated what GitHub already shows. Readers, mostly agents, need more than
a README: task-oriented guides (run over SSH, handle errors, configure a
profile) and examples they can trust.

## Decision

`gox gen` renders one section per module under `docs/content/modules/`:

- `_index.md`, the overview: the module README, as before, followed by
  links to the section's pages.
- One page per guide in `<module>/docs/*.md`. Guides live next to the code
  so a change and its documentation land in the same pull request and
  module. Each guide needs front matter with a `title`; `weight` orders
  the pages and `summary` feeds `llms.txt`. Links to other guides use
  their file name; links that leave the guides directory (`../client.go`)
  are pointed at GitHub. `examples.md` and `_index.md` are reserved.
- `examples.md`, generated from the `Example` functions of every
  non-internal package with `go/doc`: each example's doc comment, code and
  expected output. They compile and run with the tests, so the examples on
  the site cannot drift from the API.
- An index page for each directory that groups modules (`claude/`), so
  nested sections work in Hugo.

Guides that span several modules stay in `docs/content/docs/`.

Alternatives considered: hand-written pages directly in
`docs/content/modules/` (documentation drifts from the module and the
module's pull requests stop touching it), and pkg.go.dev alone (an API
reference, not guides).

## Consequences

- Guides ship in the module zip; they are small.
- A module's docs section changes whenever its README, guides or examples
  change, and `make gen-check` keeps it current.
- Pages moved from `/modules/<module>/` as a page to a section at the same
  URL; the Markdown copy is now `/modules/<module>/index.md`.
