# Agent instructions for go-x

go-x is a set of small Go libraries, used and maintained mostly by AI
agents. Every top-level library directory is a separate Go module
(`github.com/aurimasniekis/go-x/<name>`), versioned and released on its own
with tags like `ulid/v0.1.0`.

This file is the complete contributor guide. Everything CI checks can be run
locally with `make`; if `make check` passes, CI will too.

## Workflow

```sh
make tools work                          # once per clone: pinned tools + go.work
git switch -c <type>/<module>-<topic>    # e.g. feat/ulid-reset
# change code, tests, docs
make fix MODULE=<module>                 # tidy, format, regenerate (automatic fixes)
make check MODULE=<module>               # everything CI runs for that module
git commit -m "<type>(<module>): <summary>"
```

- Without `MODULE`, `make fix` and `make check` cover every module, plus the
  scripts, workflows, Markdown, YAML and docs site. Run the full
  `make check` when you change anything outside a module directory.
- Commit messages (and pull request titles, which become the squash commit)
  are [Conventional Commits](https://www.conventionalcommits.org) scoped to
  the module: `feat(ulid): add Generator.Reset`,
  `fix(ulid): reject overflowing timestamps`. Breaking: `feat(ulid)!: ...`
  plus a `BREAKING CHANGE: <migration>` footer. Repo-wide changes use
  `build`, `ci`, `docs`, `test` or `chore` without a module scope. Only
  `feat`, `fix`, `perf`, `revert` and `deps` produce a release.
- Push and open pull requests only when your operator allows it. Then:
  `gh pr create --fill`, and fill in the template's checklist.
- Never create, move or delete tags. Releases happen by merging the
  the release-please pull request (see the `release-module` skill).

## Task skills

Step-by-step checklists in `.claude/skills/`. Use them for these tasks:

| Skill | When |
| ----- | ---- |
| `add-module` | Creating a new module |
| `add-example` | Adding a runnable example project under `examples/` |
| `release-module` | Releasing, or ordering releases between dependent modules |
| `manage-dependency` | Adding or upgrading a dependency, a sibling module or a pinned tool |
| `breaking-change` | Removing or changing exported API or stored schema, deprecating, v2+ |

## Repository map

| Path | What it is |
| ---- | ---------- |
| `<module>/` | A library module (e.g. `ulid/`): `go.mod`, `doc.go`, `README.md`, `CHANGELOG.md`, code, tests, `example_test.go`, guides in `docs/` |
| `examples/<name>/` | A runnable example project combining several modules: its own Go module, never released; see the `add-example` skill |
| `modules.json` | Manifest: every module with tier, description, optional `allow` list. Source of truth for all tooling |
| `scripts/cmd/gox` | Repository automation CLI behind the make targets (`.bin/gox help`) |
| `scripts/internal/` | gox packages: structure checks, generators, release tooling, scaffold templates |
| `scripts/tools/<tool>/` | One module per pinned tool; `make tools` installs them into `.bin/` |
| `docs/` | Hugo + Hextra site; `content/modules/` is generated |
| `.github/workflows/` | `ci.yml` (required check `ci-ok`), integration (opt-in tests), release, docs, security scans |
| `release-please-config.json`, `.release-please-manifest.json` | Release automation (package list generated, versions written by release-please) |

## Commands

| Command | What it does |
| ------- | ------------ |
| `make help` | Lists every target |
| `make fix [MODULE=m]` | `go mod tidy`, gofumpt + gci formatting, regenerate generated files (`MODULE=examples/<name>` selects an example) |
| `make check [MODULE=m]` | Everything CI runs |
| `make test [MODULE=m] [MODE=isolated]` | Race tests; `MODE=isolated` sets `GOWORK=off` (published sibling versions) |
| `make cover [MODULE=m]` | Coverage profiles in `coverage/<module>.out` |
| `make patchcov BASE=origin/main` | Coverage of changed lines; CI requires 80% |
| `make lint [MODULE=m]` | golangci-lint; without `MODULE` also actionlint, markdownlint, yamllint |
| `make apidiff MODULE=m` | API changes since the module's last release, and the bump they require |
| `make fuzz MODULE=m FUZZTIME=30s`, `make bench MODULE=m` | Fuzzing and benchmarks |
| `make integration [MODULE=m]` | Opt-in suites from `.github/integration.json` (needs Docker); a skipped test fails |
| `make structure` | Tiers, cycles, forbidden names, `replace`, registries |
| `make new-module NAME=n TIER=t DESC="..."` | Scaffold and register a module |
| `make bump-sibling DEP=d [MODULE=m]` | Require the latest release of sibling `d` in the modules and examples that use it |
| `make release-check MODULE=m` | Release readiness |
| `make docs-build`, `make docs-serve` | Build (fails on broken links) or preview the docs site |
| `make hooks-install` | Optional git hooks: format staged Go files, check commit messages, quick pre-push checks |

When a check fails, its output names the file and the rule. Fix the cause;
do not weaken the check, skip it, or add `//nolint` without a reason.

## Rules

### Modules and dependencies

- **Tiers:** `foundation` modules import only the standard library and other
  foundation modules, tests included. `feature` modules may use
  justified third-party libraries; importing another feature module needs an
  `allow` entry in `modules.json`. No import cycles between modules.
- **Names:** a module name is one or more lowercase path segments
  (`ulid`, `claude/headless`); related modules share a parent directory
  that is not itself a module. The package name is the last segment
  (`claude/headless` is package `headless`): short, lowercase, one word.
  Exception: a `<parent>/core` module may take its parent's name (`policy/core`
  is package `policy`; ADR 0009). `llm/core` and `herdr/core` keep `core`.
  Never `common`, `util`, `utils`, `helpers`, `shared`, `misc` or `base`,
  and no `vN` segments. No stutter (`ulid.Parse`, not `ulid.ParseULID`).
- **Go version:** latest stable only. Library `go.mod` files say `go 1.N.P`,
  matching `modules.json`, with no `toolchain` line.
- **New dependency:** explain in the pull request what it does, why the
  standard library is not enough, its maintenance health and license, and
  what it pulls in. Tests may use `github.com/google/go-cmp` in feature
  modules; foundation modules use the standard library only.
- **Examples:** `examples/<name>` is its own module (`github.com/aurimasniekis/go-x/examples/<name>`), found by its directory, not listed in `modules.json`, never released or tagged, outside the tiers. It requires go-x modules at released versions, like a consumer, has a `README.md` (listed on the docs site) and may be a `main` package. CI builds, vets, lints and tests it in workspace and `GOWORK=off` mode whenever it or a module it requires changes; patch coverage ignores it. Examples never import each other.
- **Siblings:** require released versions only. Release the sibling first,
  then `make bump-sibling`.
- **Retiring a module:** remove it from `modules.json` (and its directory) only
  with the operator's approval, after its last release is deprecated. A
  module that still imports it keeps working while its `go.mod` requires the
  retired module at a tagged version: `make structure` treats that as an
  ordinary external dependency, and the release and bump tooling ignore it.
  Move the importers to the replacement, then drop the requirement.

### API design

- `ctx context.Context` is the first parameter of anything that does I/O or
  blocks. Never store a context in a struct. Two carve-outs, stated in the
  doc comment when used: pure local file I/O, and lifecycle methods with
  their own bounded timeout (`Close`, `Wait`).
- **Time:** `WithClock(func() time.Time)` is the one option for "now". A
  module that needs timers takes `clock.Clock` from the `clock` module and
  never redeclares it. Modules that have `WithNow` keep it as an alias and
  rename at their next breaking release.
- **Shared modules:** use `backoff`, `clock`, `apperr` and `redact` (once
  they are in `modules.json`) when a module needs that behaviour. Write no
  new hand-rolled retry loops or audit-event copies; existing duplicates
  move over gradually, one task per module.
- Wrap errors with `fmt.Errorf("...: %w", err)`. Export sentinel errors
  (`ErrX`) or error types (`XError`) that callers can branch on, and
  document which functions return them. Sentinel messages carry the package
  prefix (`errors.New("ulid: invalid length")`). The canonical option error
  is `ErrInvalidOption`.
- No panics except documented programmer errors (`Must*`, invalid
  constants).
- No package-level mutable state, no `init()`, no global logger: accept a
  `*slog.Logger` and stay silent without one.
- Useful zero values. Functional `With…` options (`New(opts ...Option)`)
  per type for optional settings, with every default documented. Config
  structs only for large value configs. New code never shares one `Option`
  type across unrelated types. Canonical names: `WithRand`, `WithClock`,
  `ErrInvalidOption`.
- `xxxtest` helper packages each have a `doc.go` and an `Example`.
  Conformance suites are `func Run(t *testing.T, newX func(t *testing.T) X)`;
  existing names stay until a breaking release.
- **Transactions:** a store that writes SQL in the caller's transaction takes
  a module-local `Querier` (`ExecContext`, `QueryContext`,
  `QueryRowContext`; never a shared module). Existing store interfaces do
  not change: add an optional `TxStore` whose methods take `q Querier`
  right after `ctx`, plus manager `XxxTx(ctx, q, ...)` methods that return
  `ErrTxUnsupported` if the store lacks it. Post-commit work takes
  `{Querier; AfterCommit(func())}`, not `sqlitedb`. See
  [transactions](docs/content/docs/transactions.md).
- State concurrency safety in every exported type's doc comment.
- Keep the exported surface minimal; use `internal/` for the rest.
- Accept interfaces, return concrete types; define interfaces where they are
  consumed.

### SQL tables

A module that owns SQL tables follows these conventions:

- **Names:** reuse the name most of the operator's services already use for
  the same concept (`event_outbox`, `login_throttle`, `audit_events`), with
  an area prefix only where a name is too generic (`auth_sessions`, not
  `sessions`). Every table also gets a name option (`WithTable`-style, like
  `sqlmigrate.WithTable`).
  Keep the `Schema` const for the defaults and offer a function that returns
  the schema for custom names.
- **Columns:** `STRICT` tables; `INTEGER`, never `BIGINT`; booleans are
  `INTEGER NOT NULL CHECK (x IN (0,1))`; JSON is `TEXT`; IDs are `TEXT`: prefixed by default
  (`<prefix>_` + lowercase ULID from the `ulid` module, one shared monotonic
  `Generator`, e.g. `ses_`, `tok_`, `evt_`, `job_`); callers may supply their
  own IDs or an ID function.
- **Durability:** `PRAGMA synchronous` is configurable (`WithSynchronous`),
  default `NORMAL`; document the trade-off (`FULL` is safer on power loss).
- **Time:** `INTEGER` milliseconds since the Unix epoch, in columns named
  `*_at` (bare `at` for an event time), no unit suffixes.
- **Install** fails with a clear error when a table of that name exists with
  different columns, instead of a silent `CREATE TABLE IF NOT EXISTS`.
  `Verify(ctx, db)` runs the same check, for apps that copy the SQL into
  their own migrations.
- Changing any of this for an existing table (including the ID format) is a breaking change (see the
  `breaking-change` skill).

### Documentation

Consumers are mostly agents that read `go doc`, examples and the module
README, so these must be complete and exact:

- A doc comment on every exported identifier, starting with its name, saying
  what it does, what errors it returns and when it panics.
- `doc.go` per package: purpose, main entry points, zero-value and
  concurrency behaviour.
- A runnable `Example` (with `// Output:`) for every main entry point.
- The module `README.md`: what it is, install, usage with code, and links.
  It becomes the overview page of the module's docs section through
  `make gen`.
- Guides in `<module>/docs/<topic>.md`: task-oriented pages (how to run
  over SSH, how to handle errors, ...) with front matter `title`, `weight`
  and `summary`. `make gen` copies them into the module's docs section;
  link other guides by file name and module code as `../file.go`.
- The docs section's Examples page is generated from the `Example`
  functions, so write examples that teach, with doc comments.
- Update `docs/content/` when behaviour or process changes; guides that
  span several modules live in `docs/content/docs/`.

### Tests

- Table-driven with named cases, `t.Parallel()` everywhere possible,
  `t.Helper()` in helpers, `t.Context()`, `t.TempDir()`, `t.Setenv()`,
  `b.Loop()`.
- Black-box (`package x_test`) by default; `*_internal_test.go` for
  invariants.
- No network, no sleeps, no wall clock: inject clocks and randomness.
- Fuzz tests for parsers and untrusted input; benchmarks for hot paths;
  a `-race` test for types documented as concurrency-safe.

### Generated files

Never edit these by hand; change the source and run `make gen` (or
`make fix`):

| Generated | Source |
| --------- | ------ |
| README module table | `modules.json` |
| `docs/content/modules/**` | `modules.json`, `<module>/README.md`, `<module>/docs/*.md` and `Example` functions |
| `packages` in `release-please-config.json` | `modules.json` |
| Module block in `.github/CODEOWNERS` | `modules.json` |
| `docs/content/examples/**` | `examples/<name>/README.md` |

`CHANGELOG.md` files and `.release-please-manifest.json` are written by
release-please; leave them alone. A new module's `CHANGELOG.md` stays empty
until its first release: release-please would append any hand-written
title after the first entry.

## Definition of done

- `make check MODULE=<module>` passes (`make check` if shared files changed; `MODULE=examples/<name>` for an example).
- New or changed behaviour is tested; at least 80% of changed lines are
  covered.
- Exported API is documented, with an `Example` for new entry points.
- Time comes from `WithClock` (or `clock.Clock` for timers); no new
  `WithNow`, no redeclared clock type.
- Retries, clocks, application errors and redaction use the shared modules,
  not new copies.
- Functions that do I/O or block take `ctx` first, or state the carve-out
  (local file I/O, `Close`/`Wait`) in the doc comment.
- Panics are only documented programmer errors.
- Options are per-type `With…` options, no shared `Option` across unrelated
  types; names `WithRand`, `ErrInvalidOption`.
- `xxxtest` packages have `doc.go`, an `Example` and a `Run` suite.
- Sentinel error messages carry the package prefix.
- README, doc comments and docs site match the new behaviour.
- SQL tables follow the SQL tables rules; a stored schema, table name, unit
  or format change is marked breaking with the migration SQL.
- Breaking changes are intended, marked (`!` / `BREAKING CHANGE:`) and
  explained; from v1 on they need a new major version.

## Never

- Commit `go.work`, `go.work.sum`, `replace` directives or `toolchain` lines.
- Require a pseudo-version of a sibling module.
- Create, move or delete tags, or push, without your operator's approval.
- Add any dependency to a foundation module, or an unjustified one anywhere.
- Silence a linter without `//nolint:<linter> // <reason>`.
- Put machine-specific paths, hostnames, emails or secrets in the
  repository: it is public.
