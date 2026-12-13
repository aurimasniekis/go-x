---
title: The data model
weight: 10
summary: "Requests, messages and parts, tools, structured output, reasoning, sealed state, and how Extra and Raw keep provider features reachable."
---

Everything is plain data in package `core`. Pointers mean "optional,
provider default when nil"; zero values are usable.

## Requests and parts

A [`Request`](../request.go) has a `Model`, `System` parts and `Messages`.
A message holds `Part` values, a tagged union selected by `Kind`:
text, image, document, tool call, tool result, reasoning, sealed and
refusal. Use the constructors (`core.Text`, `core.Image`, `core.ImageURL`,
`core.Document`, `core.ToolCallPart`, `core.ToolResultText`).
`Request.Validate` checks the structure and returns an `ErrInvalidRequest`
error before any HTTP call is made.

## Tools

Declare function tools with a JSON Schema in `Tool.Parameters`. The reply
contains `PartToolCall` parts; run them, then append `resp.Message()` and a
`RoleTool` message of `core.ToolResultText(call.ID, ...)` parts to the
history and call again. Tool-call arguments are the raw JSON the model
wrote: use `ToolCall.Decode`, which reports malformed JSON. Provider-hosted
tools use `Kind: core.ToolBuiltin` with the provider's definition in
`Tool.Raw`.

## Structured output

Set `ResponseFormat{Kind: core.FormatJSONSchema, Name, Schema, Strict}` and
decode the reply with `core.DecodeJSON[T](resp)`. An adapter whose protocol
cannot enforce a schema reports a reject-severity `Loss` (see
[errors-and-streaming.md](errors-and-streaming.md)).

## Reasoning and sealed state

`ReasoningConfig` is one neutral knob (effort, budget, summary, encrypted
content, adaptive); each adapter translates it and reports approximations
as `Loss` values. Reasoning text comes back as `PartReasoning`. Providers
also return opaque state (thinking signatures, redacted or encrypted
reasoning) as `PartSealed`. Keep these parts in the history you send back,
unchanged: they are replayed byte for byte and only to a provider of the
same `Family`; other providers drop them.

## Prompt caching

`Part.WithCache(core.CacheControl{TTL: ...})` marks a breakpoint after a
part. Providers with automatic caching ignore it.

## Escape hatches

- `Request.Extra` sends provider-specific top-level body fields as they are,
  overriding generated ones. It makes the request provider-specific.
- `Response.Raw` and `Event.Raw` keep what the provider sent, and unknown
  stream events become `EventUnknown`, so new provider features are never
  lost before this package models them.
