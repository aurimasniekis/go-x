---
title: Errors, losses and streaming
weight: 30
summary: "How HTTP and in-stream failures map to core error kinds, what Executed means here, which request features are lost, and how a stream is shaped."
---

## Errors

Every failure is a `*core.Error` whose `Provider` is the dialect name.
Branch with `errors.Is(err, core.ErrRateLimited)` and friends, and read
details with `errors.As`.

| Situation | Kind |
| --------- | ---- |
| 401, 403, 404, 429, 503 and 529, 5xx | authentication, permission, not_found, rate_limited, overloaded, upstream |
| 400 with a context-length code or message | context_length |
| 402, or a quota or balance message | quota_exhausted |
| a content-filter code | content_filter |
| other 4xx | invalid_request |
| no key when the dialect requires one, a key with a control character, a failing key function | authentication (not executed) |
| cannot connect, connection dropped | network |
| context deadline, canceled context | timeout, canceled |
| invalid JSON, stream ended early, oversized event | protocol |

`Retry-After` (seconds or an HTTP date) fills `RetryAfter`; use
`WithClock` to make dates testable. `Type` holds the server's error type
or code. Messages are scrubbed of the key and cut at 2000 bytes. Errors
that the server sends inside a 200 response, as an SSE chunk or a JSON
body (OpenRouter does this), are classified the same way.

### Executed

`Executed` tells a router whether repeating the call could do the work
twice. A response the server answered with an HTTP error is not executed.
A failure to connect (refused, DNS) is not executed either. Everything after
the request was sent (timeout, canceled, broken stream, in-stream error) is
executed, so `Retryable()` is false for it. This module never retries.

### Rate-limit headers

`x-ratelimit-*` headers are parsed into `Response.RateLimits` (and the
stream's start event), with reset durations turned into times by the
client's clock. They are nil when the server sends none.

## Losses

| Feature | Severity | When |
| ------- | -------- | ---- |
| `response_format.json_schema` | reject | dialect without `JSONSchema`; with `AllowLosses` it sends json_object |
| `document`, `document.url`, `image.file_id` | reject | no document support, or a media source Chat Completions cannot take |
| `tool.<name>` | reject | a builtin tool without its raw definition |
| `top_k`, `cache_key`, `service_tier`, `metadata` | drop | the dialect has no such field |
| `reasoning`, `reasoning.summary`, ... | drop | see [Reasoning](reasoning.md) |
| `reasoning.budget_tokens`, `reasoning.effort`, `tool_result.is_error` | approximate | carried approximately |
| `assistant.sealed`, `assistant.reasoning`, `user.content`, `tool_result.image`, `system.image` | drop | content the message type cannot carry |

Losses that do not reject are listed in `Response.Losses`.

## Streaming

`Stream` yields `start` (with the response ID, model, losses and rate
limits) on the first chunk, then parts. Reasoning, text and refusal are one
open part at a time; a part of another kind closes it. Tool calls are keyed
by the server's `index`, so parallel calls whose argument fragments
interleave are folded correctly. A call without an ID gets a synthesized
`call_<n>`, where n counts the tool calls of that one reply (Generate and Stream number them the same way). The numbering restarts with every reply, so a server that never sends IDs produces the same IDs in different turns; callers that need unique IDs across turns must rewrite them. Without an `index`, each fragment that names a function starts a new call. Usage in the final chunk (the adapter asks for it with
`stream_options`) becomes a `usage` event. `stop` comes at `[DONE]`; a
stream that ends with a finish reason but no `[DONE]` is accepted, one
that ends before either is a protocol error.

The first event of each chunk carries the chunk in `Event.Raw`. A chunk
with delta fields the adapter does not know (in the choice with index 0),
or no choices and no usage, also yields `core.EventUnknown` with the chunk
in `Raw`, even when the same chunk produced content events.

A finish reason of `stop` with tool calls is reported as `StopToolUse`,
because several servers use it that way; `stop` with a refusal and no text
is `StopRefusal`.
