---
title: Design principles and style guide
weight: 2
summary: "Rules every module follows: tiers, naming, dependencies, API design, context, errors, state, docs."
---

These rules build on [Effective Go](https://go.dev/doc/effective_go),
[Go Code Review Comments](https://go.dev/wiki/CodeReviewComments) and the
[Google Go Style Guide](https://google.github.io/styleguide/go/). Where they
are silent, this page decides. Linters enforce what they can (see
`.golangci.yml`); reviewers enforce the rest.

## Modules and tiers

- **Foundation** modules depend on the standard library only, plus other
  foundation modules. Put small, widely reused building blocks here.
- **Feature** modules may depend on foundation modules and on carefully
  chosen third-party libraries.
- A foundation module never imports a feature module. Modules never form
  cycles. A feature module that imports another feature module needs an
  entry in its `allow` list in `modules.json` and a justification in the
  pull request.
- `make structure` enforces all of this in CI.

## Naming

- Package names are short, lowercase, single words and match the last
  segment of the module directory: `llm`, not `llmclient` or `llm_client`.
- Related modules can share a parent directory: `claude/headless` and
  `claude/settings` are separate modules with packages `headless` and
  `settings`. The parent (`claude/`) is never a module itself, and a module
  never contains another module. See ADR 0007.
- No stutter: `llm.Client`, not `llm.LLMClient`; `ulid.Parse`, not
  `ulid.ParseULID`.
- Never name a module, package or directory `common`, `util`, `utils`,
  `helpers`, `shared`, `misc` or `base`. Name things after what they provide.
- Error variables are `ErrSomething`; error types are `SomethingError`.

## Dependencies

- Prefer the standard library. Every new third-party dependency needs a
  justification in the pull request: what it does, why the standard library
  is not enough, how well it is maintained and what it pulls in. See
  [dependencies](contributing/dependencies.md).
- Tests may use `github.com/google/go-cmp` in feature modules. Any other test
  dependency needs the same justification. Foundation modules use only the
  standard library, tests included.

## API design

- **Accept interfaces, return concrete types.** Define interfaces where they
  are consumed, not next to the implementation.
- **Keep the exported surface small.** Use `internal/` freely; it can be
  changed without a release note.
- **Zero values are useful.** A zero `Generator`, `Client` or `Config` should
  either work with sensible defaults or fail clearly on first use.
- **Configuration:** use functional options (`New(opts ...Option)`) for
  constructors with optional settings, and keep that choice consistent within
  a module. Use a config struct only when the settings are data, for example
  loaded from a file. Document every default.
- **Generics** only where they remove real duplication or add type safety
  that would otherwise need code generation. `ulid.ID[K]` is an example.
- **Mark unstable API** in its doc comment ("Experimental: ...") and leave it
  out of the v1 promise until it settles.
- **Deprecate before removing.** Add a `// Deprecated: use X instead.`
  paragraph and keep the old API for at least one minor release, or until
  the next major version for v1+ modules.

## Context

- `context.Context` is the first parameter of every function that does I/O,
  blocks or may take long. Name it `ctx`.
- Never store a context in a struct. Pass it down the call chain.
- Honour cancellation: return promptly with `ctx.Err()` (wrapped) when the
  context is done.

## Errors

- Wrap with `%w` and add context: `fmt.Errorf("read config: %w", err)`.
- Export sentinel errors (`var ErrNotFound = errors.New("pkg: not found")`)
  or typed errors where callers need to branch, and document which functions
  return them. Callers use `errors.Is` and `errors.As`.
- Error strings are lowercase, without trailing punctuation, and start with
  the package name for sentinels.
- **Never panic in library code**, except for programmer errors such as an
  invalid constant passed to a `Must` function. Document every panic in the
  function's doc comment.

## State, logging and concurrency

- No package-level mutable state and no `init()` side effects. Constants,
  sentinel errors and compiled regular expressions are fine.
- No global loggers. Accept a `*slog.Logger` (for example through an option)
  and stay silent when none is given.
- Every goroutine has a clear owner and a way to stop: a context, a `Close`
  method or a `WaitGroup` the caller waits on.
- Document whether each exported type is safe for concurrent use. "Safe for
  concurrent use" and "must not be copied after first use" belong in the type
  comment.

## Documentation

- Every exported identifier has a doc comment that starts with its name and
  is a full sentence.
- Every package has a `doc.go` with an overview: what the package is for,
  the main entry points, and concurrency and zero-value behaviour.
- Every module has runnable `Example` functions for its main entry points.
  They show on pkg.go.dev and run as tests.
- pkg.go.dev is the API reference. Module READMEs and this site link to it
  rather than repeating it.
