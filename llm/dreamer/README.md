# llm/dreamer

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/dreamer.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/dreamer)

Memory consolidation for [llm/memory](https://aurimasniekis.github.io/go-x/modules/llm/memory/). A *dream* reads
new evidence (Claude Code transcripts, logs, a host's own items), asks a
model what to change in a memory collection, checks every proposed change in
code and stores the result as a proposal for review. Reviewers accept,
reject or comment, and later dreams learn from that feedback. Any llm/core
provider works in structured-ops mode; Claude Code works in workspace mode
through claude/headless.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/dreamer@latest
```

## Usage

```go
store, err := memory.New(blobs, heads, memory.WithRejectStale()) // the llm/memory store agents use, in strict mode
if err != nil {
    return err
}
transcripts := os.DirFS(claudeConfigDir)
d, err := dreamer.New(store,
    dreamer.Model(provider, "claude-sonnet-5-5"), // any core.Provider
    dreamer.WithSources(
        dreamer.TranscriptSource("chat", transcripts, sessionFiles),
        dreamer.TextSource("logs", os.DirFS(logDir), []string{"app.log"}),
    ),
    dreamer.WithBudget(dreamer.Budget{MaxEvidenceBytes: 256 << 10}),
)
if err != nil {
    return err
}
scope := memory.MustParseScope("project/demo/role/planner")

p, err := d.Run(ctx, dreamer.Plan{Scope: scope})
if err != nil {
    return err // dreamer.ErrDreamOpen while a proposal waits for review
}
for _, op := range p.Accepted {
    fmt.Println(op.Kind, op.Path, op.Reason)
}
for _, r := range p.Rejected {
    fmt.Println("rejected:", r.Op.Kind, r.Op.Path, r.Reason)
}

// Later, after a person (or a policy) looked at it:
_, err = d.Accept(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Text: "Good."})
// or d.Reject / d.Comment; later dreams see the feedback.
```

Workspace mode with Claude Code:

```go
d, err := dreamer.New(store, dreamer.Headless(headless.New(headless.WithModel("sonnet"))),
    dreamer.WithBudget(dreamer.Budget{MaxTurns: 30, MaxCost: core.Cost{Currency: "USD", Amount: core.CostUnit}}))
```

Guardrails are enforced in code for every backend: deletes and large
rewrites cite real evidence, ops and deletes are capped, pinned notes and
protected paths are read-only, secrets are masked in evidence and rejected in
changes, and a workspace may hold only the edits its report lists.
Proposals wait for review unless a plan sets `AutoMerge`.

Sub-package `dreamertest` has a scripted backend for host tests and the
conformance suite for evidence sources.

## Guides

- [Backends](docs/backends.md): model mode, workspace mode, budgets and
  writing a backend.
- [Evidence](docs/evidence.md): transcripts, logs and custom sources;
  cursors and budgets.
- [Guardrails](docs/guardrails.md): every check, its defaults and how to
  tune it.
- [Review and feedback](docs/review.md): proposals, accept, reject,
  comment, partial accepts and auto-merge.
- [Scheduling](docs/scheduling.md): when to dream, one proposal at a time,
  and running dreams from a job queue.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). Stored proposals are JSON in the
state collection; their format may change before 1.0.
