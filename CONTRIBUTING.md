# Contributing

Thanks for helping. This file covers the workflow; the
[contributing guides](https://aurimasniekis.github.io/go-x/docs/contributing/)
and the [design principles](https://aurimasniekis.github.io/go-x/docs/design/)
cover the details.

## Before you start

- **Bugs and small fixes:** open a pull request directly, or an issue first
  if you are unsure.
- **New features:** open a feature request issue to agree on the API.
- **New modules:** open a "New module proposal" issue first. See
  [adding a module](https://aurimasniekis.github.io/go-x/docs/contributing/adding-a-module/).
- **Security issues:** never in public; see [SECURITY.md](SECURITY.md).

## Setup

You need the latest stable Go, `make`, Node.js (`npx`) and
[uv](https://docs.astral.sh/uv/) (`uvx`). Everything else is pinned in the
repository:

```sh
make tools    # build the pinned tools into .bin/
make work     # generate go.work for editing across modules
make check    # run everything CI runs
```

`make hooks-install` installs optional git hooks that format and lint
before each commit.

## Making a change

1. Fork the repository and create a branch.
2. Make the change, following the
   [design principles](https://aurimasniekis.github.io/go-x/docs/design/)
   and the [testing guide](https://aurimasniekis.github.io/go-x/docs/testing/).
3. Run `make check MODULE=<name>` (or `make check` for everything).
4. Open a pull request. Its title must be a
   [Conventional Commit](https://www.conventionalcommits.org) scoped to the
   module, because pull requests are squash-merged and the title becomes the
   changelog entry:

   ```text
   feat(ulid): add Generator.Reset
   fix(ulid): reject overflowing timestamps
   feat(ulid)!: rename ID.Kind to ID.Prefix
   docs: explain release ordering
   ```

   Mark breaking changes with `!` or a `BREAKING CHANGE:` footer in the pull
   request description.

CI checks every module you change, and every module that depends on it, in
workspace and isolated modes. It also requires 80% coverage of the changed
lines and compares the public API with the latest release.

## Rules that CI cannot check

- Keep the exported API small, and document every exported identifier.
- Add an `Example` for new entry points.
- Justify every new dependency in the pull request description: what it
  does, why the standard library is not enough, its maintenance health and
  what it pulls in.
- Never commit `go.work`, `replace` directives or generated files edited by
  hand; run `make gen` instead.

## Releases

Maintainers release by merging the release pull requests that
release-please opens. Contributors never tag. See
[releasing](https://aurimasniekis.github.io/go-x/docs/contributing/releasing/).
