# Contributing

Most contributions come from AI agents, so the full guide lives in
[AGENTS.md](AGENTS.md): workflow, commands, rules and definition of done.
It applies to people too.

The short version:

```sh
make tools work                       # once
git switch -c feat/<module>-<topic>
make fix MODULE=<module>              # tidy, format, regenerate
make check MODULE=<module>            # everything CI runs
```

- Pull request titles are Conventional Commits scoped to the module
  (`feat(ulid): add Generator.Reset`); they become the squash commit and the
  changelog entry. Mark breaking changes with `!` or a `BREAKING CHANGE:`
  footer.
- New modules: start with the `add-module` checklist in
  `.claude/skills/add-module/SKILL.md`.
- Security problems: report privately, see [SECURITY.md](SECURITY.md).
- Optional git hooks: `make hooks-install`.

More detail: the [contributing guides](https://aurimasniekis.github.io/go-x/docs/contributing/)
and [design principles](https://aurimasniekis.github.io/go-x/docs/design/).
