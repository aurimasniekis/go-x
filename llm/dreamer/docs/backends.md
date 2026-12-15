---
title: Backends
weight: 10
summary: "Model mode with any llm/core provider, workspace mode with Claude Code, budgets and spend, and writing a backend of your own."
---

A backend turns one dream's `Input` into a `Report`. Whatever it is, its
ops go through the same [guardrails](guardrails.md) before anything is
stored.

## Model mode: any llm/core provider

```go
backend := dreamer.Model(provider, "claude-sonnet-5-5",
    dreamer.WithPricing(core.Pricing{Currency: "USD", Input: "3", Output: "15"}),
    dreamer.WithRequest(func(r *core.Request) {
        r.Reasoning = &core.ReasoningConfig{Effort: core.EffortLow}
    }),
)
```

`provider` is any `core.Provider`: llm/anthropic, llm/openaichat,
llm/openairesponses, llm/gemini, a configured llm/providers preset or an
llm/router. Each request carries:

- the fixed method (`dreamer.Method`) plus your `WithInstructions`, as the
  system prompt;
- the current index of the collection;
- the full text of the notes most related to the evidence chunk, within
  `Budget.NoteBytes`: first open conflicts and expired notes, then pinned
  notes, then notes sharing the most words with the chunk;
- open legacy conflict siblings (none are written any more), expired notes and recent reviewer feedback;
- one chunk of evidence (`Budget.ChunkBytes`), in delimited blocks with
  IDs.

The reply must be a JSON `Report` (`dreamer.ReportSchema()` is sent as the
response format). Evidence larger than one chunk takes several requests in
order; the ops accepted for one chunk are applied before the next, so later
chunks build on them.

Without `WithPricing`, `Spend.Cost` stays zero and `Budget.MaxCost`
cannot be used (`ErrInvalidOption`). With it, the dream stops between
chunks once the cost reaches `MaxCost`. The proposal keeps the ops so far,
`BudgetExhausted` is set, and the evidence cursors are not advanced, so the
next dream sees the same evidence again.

## Workspace mode: Claude Code

```go
backend := dreamer.Headless(headless.New(),
    dreamer.WithHeadlessOptions(headless.WithModel("sonnet"), headless.WithSafeMode()),
)
```

The dreamer creates a workspace folder (`WithWorkDir`, default the system
temporary directory) with:

- `memory/`: the collection's files and a generated `MEMORY.md`;
- `evidence/0001.txt`, ...: one file per evidence item, its ID on the first
  line;
- `DREAM.md`: the method, the rules of the workspace, the list of evidence
  files and the index, conflicts, expired notes and feedback.

Claude Code runs there in print mode with:

- only the Read, Glob, Grep, Edit and Write tools (`--tools`), allowed by
  the rules `Read(./**)`, `Edit(./memory/**)` and `Write(./memory/**)`
  with `acceptEdits` permissions; anything else would need a permission
  prompt, which print mode refuses;
- `--strict-mcp-config` and `--setting-sources` with no sources, so no MCP
  servers and no user, project or local settings (allow rules, hooks) from
  the machine's configuration;
- no session persistence, `--max-turns` from `Budget.MaxTurns` and
  `--max-budget-usd` from `Budget.MaxCost` (USD only). Running out of
  either stores the proposal with `BudgetExhausted` set, like `ErrBudget`.

It must end with the report as structured output. `WithHeadlessOptions`
are applied last and can override any of this.

Plugins installed in claude's configuration directory still load. For a run
fully apart from the machine's configuration, give the client a fresh one
(`headless.WithConfigDir` or `headless.WithConfigFS`). Claude Code's auto
memory is turned off (`CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` and
`autoMemoryEnabled=false` in `--settings`): its system-prompt instructions use
another note format (nested `metadata.type`) than the collection's, and
the notes it wrote would be refused. `WithHeadlessOptions` can override this. The evidence files
in the workspace are masked, but the transcripts and logs they came from are
not: where that matters, run claude as a user that cannot read them.

The dreamer then compares the workspace with the collection:

- each reported create, update, move or merge takes its content from the
  workspace file;
- a reported op whose effect is not in the workspace is rejected;
- a change no op reported is rejected and never proposed;
- symbolic links, special, oversized and binary files, and hidden files the
  agent created, changed or removed, are ignored and listed as rejected.
  Hidden files left as they were (such as `.memory/policy.json`) and the
  index are not changes, so they do not stop an auto-merge.

The surviving ops then pass the guardrails like in model mode. The agent's
file access is never trusted on its own. The workspace is removed after the
dream. The client must run claude on the same machine, because the
workspace is a local folder.

`Spend` comes from the CLI's result: one request, its turns, token usage and
`total_cost_usd`.

## Writing a backend

Implement `Backend`:

```go
type Backend interface {
    Dream(ctx context.Context, in *dreamer.Input) (*dreamer.Output, error)
}
```

Return the report and what it cost. A backend that works in steps can call
`in.Check(ctx, ops)` between steps to learn which ops the guardrails accept,
and `in.Current()` to see the files after them. A backend that edits files
implements `WorkspaceBackend` and works in `in.Dir`. To stop early on a
budget, return the output so far with an error wrapping `ErrBudget`.

For host tests, `dreamertest.New` (structured ops) and
`dreamertest.NewWorkspace` (file edits) are scripted backends.
