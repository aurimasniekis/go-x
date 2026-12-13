---
title: Reasoning
weight: 20
summary: "How core.ReasoningConfig is written for each dialect, how reasoning text comes back, and how it is replayed."
---

`core.ReasoningConfig` is translated by the dialect's `Reasoning` style.
Anything that has to be approximated or cannot be sent is reported as a
`core.Loss` on the response.

| Style | Presets | Request fields |
| ----- | ------- | -------------- |
| `ReasoningOpenAIEffort` | OpenAI, xAI, Ollama, vLLM | `reasoning_effort`: the effort, or `none` when disabled |
| `ReasoningDeepSeekThinking` | DeepSeek | `thinking: {type: enabled\|disabled}` and `reasoning_effort` `low`, `high` or `max` |
| `ReasoningOpenRouter` | OpenRouter | `reasoning: {effort\|max_tokens\|enabled}` |
| `ReasoningNone` | LM Studio, zero dialect | nothing; a reasoning request is dropped with a loss |

## Efforts and budgets

- `Enabled: false` or `EffortNone` switches reasoning off.
- A `BudgetTokens` value wins over `Effort`. OpenRouter takes it as
  `max_tokens`. The other styles have no budget: it is mapped to the nearest
  effort (up to 512 tokens minimal, 4096 low, 16384 medium, above that high)
  and an approximate `reasoning.budget_tokens` loss is reported.
- DeepSeek has three levels: minimal and low send `low`, medium and high send
  `high`, xhigh sends `max`; a changed level is an approximate
  `reasoning.effort` loss.
- `Summary` and `IncludeEncrypted` have no Chat Completions equivalent and are
  dropped with a loss; `Adaptive` alone is dropped too.

## Reasoning in replies

Responses are read from either `reasoning_content` (DeepSeek and others) or
`reasoning` (OpenRouter, Ollama, vLLM). The text becomes a
`PartReasoning` part placed before the answer; in a stream it is a part of
its own, closed when the answer starts. Everything else the server sends
about reasoning (OpenRouter's `reasoning_details`) stays in `Raw`.

## Reasoning in history

`ReasoningHistoryField` names the assistant-message field that carries
earlier reasoning text back. DeepSeek needs it for tool-calling turns in
thinking mode (`reasoning_content`); OpenRouter, Ollama and vLLM use
`reasoning`. With an empty field, as for OpenAI, reasoning parts are left
out of the history silently: the API does not accept them.

Sealed parts (signatures, encrypted reasoning) belong to other protocol
families and cannot be replayed to Chat Completions; they are dropped with a
`assistant.sealed` loss.
