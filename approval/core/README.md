# approval

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/approval/core.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/approval/core)

Ask people to approve one exact operation, and let the approval be used once.
The module is `approval/core`; its package is `approval`.

- An approval is bound to the digest of an operation: who asks, runs it, it is
  done for and owns the workload, the action, the resource and every parameter.
- Ordered steps, each needing a number of different approvers from a group your
  application resolves.
- The requester and the executor cannot approve unless the requirement says so.
- Use is checked against what your policy asks for now, not what it asked then.
- Memory and SQLite stores, with a conformance suite for your own.

## Install

```sh
go get github.com/aurimasniekis/go-x/approval/core@latest
```

## Usage

```go
m, err := approval.New(store, resolver)

op := approval.Operation{Requester: "build-agent", Action: "deploy", Resource: "service/api",
    Parameters: map[string]any{"version": "1.4.0"}}
need := approval.Requirement{Steps: []approval.Step{{Approvers: "maintainers", Count: 1}}}

r, err := m.Request(ctx, op, need) // pending, or the open request for op
// ... a maintainer, in another request of your application:
r, err = m.Decide(ctx, r.ID, approval.Vote{Actor: "maria", Approve: true})
// ... on retry, after evaluating your policy again:
if _, err := m.Consume(ctx, r.ID, op, need); err != nil {
    return err // not approved, changed, expired or already used
}
deploy()
```

The package does not decide who may file, read or list requests, and it does
not authenticate actors: your application does both.

## What is guaranteed

- Of any number of concurrent `Consume` calls, at most as many succeed as the
  approval has uses.
- It is at most once, not exactly once: a crash between `Consume` and the
  operation loses the use.
- What is not in the `Operation` is not approved. Put a digest of a request
  body or a file in `Parameters` if it changes the effect.
- With SQLite's default `synchronous=NORMAL`, a power loss can undo a spent
  use. See [storage](docs/storage.md).

## Guides

- [Enforcing an approval](docs/enforcing.md): the order of calls, policy
  changes and what approvers see.
- [Storage](docs/storage.md): SQLite, transactions, durability and audit.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
