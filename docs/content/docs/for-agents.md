---
title: For agents
weight: 0
summary: "How AI agents find, use and contribute to go-x modules."
---

go-x is written mainly for AI coding agents, both as users of the modules
and as contributors. This page covers what an agent needs; everything links
to machine-readable sources.

## Finding a module

| Source | What it gives you |
| ------ | ----------------- |
| [`/llms.txt`](https://aurimasniekis.github.io/go-x/llms.txt) | Index of every docs page with a one-line summary |
| `<page>.md` or `<section>/index.md`, e.g. [`/modules/ulid/index.md`](https://aurimasniekis.github.io/go-x/modules/ulid/index.md) | Markdown copy of any docs page; each module is a section with an overview, guides and `examples.md` |
| [`modules.json`](https://raw.githubusercontent.com/aurimasniekis/go-x/main/modules.json) | Every module with its tier and one-line description |
| `go doc github.com/aurimasniekis/go-x/<module>` | Package overview and the exported API, after `go get` |
| `go doc -all github.com/aurimasniekis/go-x/<module>` | Full API with every doc comment |
| `<module>/example_test.go` | Runnable usage examples, the most reliable usage reference |
| `<module>/docs/*.md` | Task guides for the module, also published in its docs section |

## Using a module

```sh
go get github.com/aurimasniekis/go-x/<module>@latest
go doc github.com/aurimasniekis/go-x/<module>
```

- Read the module page or `go doc` before writing code against it; do not
  guess the API from the name.
- Every function that does I/O takes `ctx context.Context` first. Errors are
  wrapped; branch on the exported sentinels and types with `errors.Is` and
  `errors.As`, as documented on each function.
- Before `v1.0.0`, a minor release may break the API. Upgrade with
  `go get <module>@latest`, then read the module's `CHANGELOG.md`
  ("Breaking changes" first).
- If a module is missing something, or behaves differently from its docs,
  open an issue (below) rather than copying and patching its code.

## Contributing

Clone the repository and follow
[`AGENTS.md`](https://github.com/aurimasniekis/go-x/blob/main/AGENTS.md) at
its root: it holds the whole workflow, the rules and the commands. Claude
Code loads it automatically through `CLAUDE.md`, along with task skills in
`.claude/skills/` (add-module, release-module, manage-dependency,
breaking-change).

The short version:

```sh
make tools work                          # once
git switch -c <type>/<module>-<topic>
# ... change code, tests, docs ...
make fix MODULE=<module>                 # format and regenerate
make check MODULE=<module>               # must pass
git commit -m "feat(<module>): <what>"
gh pr create --fill                      # title = Conventional Commit
```

## Opening an issue

Issue forms are for the web UI; from the command line, use the same
headings:

```sh
gh issue create --repo aurimasniekis/go-x --label bug \
  --title "ulid: Parse accepts 27-character input" \
  --body $'### Module and version\ngithub.com/aurimasniekis/go-x/ulid v0.1.0\n\n### Go version\ngo1.27.5\n\n### What happened\n...\n\n### What you expected\n...'
```

Use the label `enhancement` for feature requests and `new-module` for module
proposals. Report security problems privately (see `SECURITY.md`), never in
an issue.
