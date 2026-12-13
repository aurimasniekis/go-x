---
title: Thinking and sealed state
weight: 20
summary: "Reasoning settings, thinking signatures, redacted thinking and server tool blocks, and how they replay."
---

## Asking for reasoning

`core.ReasoningConfig` maps to the API like this:

- `Enabled: false`, or `Effort: none`, sends `thinking: {type: "disabled"}`.
- `BudgetTokens` sends the older budgeted form `{type: "enabled", budget_tokens}`. The budget is raised to the API minimum of 1024 and kept below `max_tokens`, each with a loss; if `max_tokens` leaves no room, thinking is not enabled (loss). Temperature and top_k are dropped (loss) because thinking forbids them; this applies to adaptive thinking (the effort form) as well. Newer models reject budgets; use effort there.
- Anything else (an effort, `Adaptive`, `Enabled: true`, `Summary`) sends `thinking: {type: "adaptive"}`, and an effort also sets `output_config.effort` (`minimal` becomes `low`).
- `Summary` adds `display: "summarized"`, which newer models need to return readable thinking text; by default they return it empty.

## What comes back

A thinking block becomes two parts: a `PartReasoning` with the text (possibly empty) and a `PartSealed` with `Family: "anthropic"`, `Type: "signature"` and the signature. A `redacted_thinking` block is a sealed part of type `redacted_thinking`. Any other block type (`server_tool_use`, `web_search_tool_result`, `compaction` and whatever the API adds later) is a sealed part whose `Type` is the block type and whose `Data` is the block's JSON. When streaming, such a block is delivered whole when it ends.

## Replaying

Append `Response.Message()` to the next request and the same blocks go back: a reasoning part followed by its signature becomes one thinking block, redacted and raw blocks are sent verbatim. Rules:

- Reasoning without a following Anthropic signature cannot be replayed and is dropped (loss).
- A signature without its reasoning part, sealed parts of another family and raw blocks that are not valid JSON are dropped (loss).
- Keep the parts in order and unchanged. Newer models check that thinking blocks belong to the conversation that produced them.
