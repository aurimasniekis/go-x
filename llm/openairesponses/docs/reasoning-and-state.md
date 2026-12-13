---
title: Reasoning and conversation state
weight: 10
summary: "Stateless versus stored conversations, how reasoning items travel as sealed parts, summaries, and what happens to state from other providers."
---

Reasoning models think before they answer, and the Responses API wants that
thinking back on the next turn of a tool-using conversation. This adapter
carries it as opaque `core.PartSealed` parts so you never handle it.

## Stateless mode (default)

```go
c := openairesponses.New(openairesponses.WithAPIKey(key))
req.Reasoning = &core.ReasoningConfig{Effort: core.EffortMedium, Summary: true}
```

The client sends `"store": false` and, whenever the request configures
reasoning, `"include": ["reasoning.encrypted_content"]`. The server keeps
nothing; each reasoning item comes back with encrypted content. The
adapter returns it as one sealed part of family `openai-responses` whose
`Data` is the whole item as JSON. Append the reply to the history and
call again:

```go
resp, _ := c.Generate(ctx, req)
req.Messages = append(req.Messages, resp.Message(), toolResults)
resp, _ = c.Generate(ctx, req)
```

`resp.Message()` keeps reasoning and sealed parts in order. On the next
call every sealed part of this family is sent back unchanged, so you can
store the conversation (it marshals to JSON) and continue it in another
process.

Rules the adapter applies when building input:

- Sealed parts of another family (an Anthropic signature, a Gemini thought
  signature) are dropped with a `SeverityDrop` loss named `sealed`.
- A reasoning item without encrypted content cannot be replayed without
  storage, and sending a function call without its reasoning item makes the
  server reject the request. The adapter therefore fails with a
  `SeverityReject` loss named `sealed.reasoning`. This happens when the
  first call did not set `Request.Reasoning` (encrypted content is only
  requested when it is set, because non-reasoning models reject it): set
  it, even as an empty `&core.ReasoningConfig{}`, or use `WithStateless(false)`.
- `core.PartReasoning` parts (the readable summary) are for display and are
  not sent back; the sealed item already contains them.

## Summaries and effort

`ReasoningConfig.Summary` requests `"summary": "auto"`; the text arrives
as `PartReasoning` parts with `Summary: true`, streamed as deltas. Servers
that expose raw reasoning text produce `PartReasoning` parts with
`Summary: false`.

`Effort` is passed through (`none`, `minimal`, `low`, `medium`, `high`,
`xhigh`); which values a model accepts is the server's decision. The API has
no token budget, so `BudgetTokens` maps to `low` (up to 1024), `medium` (up to
8192) or `high` and records an approximate loss. `Enabled: ptr(false)` means
effort `none`. `Adaptive` has no equivalent and records an approximate loss.

## Stored mode

```go
c := openairesponses.New(openairesponses.WithStateless(false))
req.Extra = map[string]json.RawMessage{"previous_response_id": json.RawMessage(`"resp_123"`)}
```

With stateless mode off, `store` is left to the server (which stores by
default), reasoning items are replayed as received, and encrypted content
is requested only when `IncludeEncrypted` is set. To continue a stored
response, set `previous_response_id` in `Extra` and send only the new
messages; the adapter does not track response IDs for you. `Response.ID`
is the value to use.

## Hosted tools

Items such as `web_search_call` and `code_interpreter_call` are kept whole
as sealed parts whose `Type` is the item type, and replayed with the
history. Declare a hosted tool with `core.Tool{Kind: core.ToolBuiltin, Name:
"web_search", Raw: json.RawMessage(`{"type":"web_search"}`)}`: `Raw` is sent
as the tool definition.
