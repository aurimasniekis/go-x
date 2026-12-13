---
title: How requests and replies are mapped
weight: 20
summary: "The exact translation between llm/core types and the Gemini wire format, thought signatures, call IDs, losses, stop reasons, usage and error classification."
---

## Request

| core | Gemini |
| ---- | ------ |
| `Model` | URL path `models/<model>`; `models/x` and `tunedModels/x` are used as given |
| `System` parts and system or developer messages | `systemInstruction` (text only; messages inside the conversation are moved, with an approximate `messages.system_role` loss) |
| user and tool messages | `contents` with role `user` |
| assistant messages | `contents` with role `model` |
| neighbouring messages of one role | merged into one content |
| text and refusal parts | `text` |
| image and document parts | `inlineData` (bytes, MIME type required), or `fileData` for a URL or file ID |
| tool call part | `functionCall` (`id` is sent only when it is not a synthetic one) |
| tool result part | `functionResponse` with the function name found from the call |
| reasoning part | dropped silently: thought summaries are not needed to continue |
| sealed part, family `gemini`, type `thought_signature` | `thoughtSignature` on the preceding part, or on an empty text part when none precedes |
| function tools | one `functionDeclarations` tool with `parametersJsonSchema` |
| builtin tools | `Tool.Raw` as its own entry of `tools` |
| tool choice auto, none, required, tool | `functionCallingConfig` mode `AUTO`, `NONE`, `ANY`, `ANY` with `allowedFunctionNames` |
| `MaxOutputTokens`, `Temperature`, `TopP`, `TopK`, `Stop`, `Seed` | the same `generationConfig` fields; unset ones are not sent |
| `ResponseFormat` | `responseMimeType`, `responseJsonSchema` |
| `Reasoning` | `thinkingConfig` (see [using-gemini.md](using-gemini.md)) |
| `Extra` | merged into the top-level body, replacing generated fields of the same name; a `generationConfig` key replaces the whole generated object |

The body is built deterministically; the tests compare it with golden files.

## Losses

Reported on `Response.Losses` (and on the start event of a stream):

| Feature | Severity | When |
| ------- | -------- | ---- |
| `tool.builtin` | reject | a builtin tool without `Raw` |
| `reasoning.effort` | approximate / drop | an effort was turned into a budget / an unknown effort |
| `tool.strict` | approximate | `Strict` function schemas cannot be enforced |
| `parallel_tool_calls` | approximate | forbidding parallel calls is not possible |
| `messages.system_role` | approximate | a system message inside the conversation was moved |
| `tool_choice` | drop | a choice without function tools, or an unknown mode |
| `system.<kind>`, `tool_result.<kind>` | drop | a non-text part where only text is carried |
| `sealed.<family>` | drop | sealed state from another provider family |
| `cache_key`, `service_tier`, `user`, `metadata` | drop | no equivalent field |

A reject loss fails the call with `*core.LossError` (matching
`core.ErrUnsupported`) before any HTTP call, unless `AllowLosses` is set.
Cache breakpoints on parts are ignored without a loss: Gemini caches
implicitly; use `Extra["cachedContent"]` for an explicit cached content.

A request the API certainly rejects is an `invalid_request` error before any
HTTP call: inline media without a MIME type, media with no source, a tool
result for a call that is not in the history, tool-call arguments that are
not JSON, a schema format without a schema, invalid `Extra` JSON.

## Reply

- Parts: text becomes text parts; `thought: true` text becomes reasoning
  parts (summaries); each `functionCall` becomes a tool-call part;
  a `thoughtSignature` becomes a sealed part right after the part that
  carried it. Parts of other kinds (code execution, inline data) become
  `EventUnknown` events, and stay in `Response.Raw` for `Generate`.
- Call IDs: the API's `id` when there is one, otherwise
  `gemini_call_<n>_<name>` with `n` counting the calls of the reply from 1.
  They are deterministic for a reply and repeat across replies (each reply
  counts from 1), so key tool results by call ID within one turn only. The
  adapter does not send them back.
- Only the first candidate is read.
- Stop reasons: `STOP` is `end_turn`, or `tool_use` when the reply has a
  function call; `MAX_TOKENS` is `max_tokens`; `SAFETY`, `RECITATION`,
  `BLOCKLIST`, `PROHIBITED_CONTENT`, `SPII` and the image variants are
  `content_filter`; `MALFORMED_FUNCTION_CALL` and similar are `error`;
  anything else is `unknown`. The API does not say which stop sequence
  matched, so `stop_sequence` is never reported.
- A blocked prompt (`promptFeedback.blockReason` and no candidate) is an
  error of kind `content_filter`.
- Usage: `promptTokenCount` is `Input` (it includes cached tokens, so
  `InputIncludesCache` is true; `toolUsePromptTokenCount` is added to it),
  `cachedContentTokenCount` is `CacheRead`, `candidatesTokenCount` is
  `Output`, `thoughtsTokenCount` is `Reasoning` and is not part of `Output`.
  A category the API did not send is nil.

## Errors

| Situation | Kind |
| --------- | ---- |
| `INVALID_ARGUMENT` (400) | `invalid_request`; `context_length` when the message says the input is too long or over the token limit; `authentication` for "API key not valid" |
| `FAILED_PRECONDITION` | `permission` (unsupported location, billing not enabled) |
| 401, `UNAUTHENTICATED` | `authentication` |
| 403, `PERMISSION_DENIED` | `permission` |
| 404, `NOT_FOUND` | `not_found` |
| 429, `RESOURCE_EXHAUSTED` | `rate_limited` |
| 503, `UNAVAILABLE` | `overloaded` |
| 500, `INTERNAL` | `upstream` |
| 504, `DEADLINE_EXCEEDED` | `timeout`, with `Executed` set |
| other statuses | `core.KindForStatus` |
| connection never made | `network`, not executed |
| failure after the request was sent | `network` or `timeout`, `Executed` set |
| idle stream, deadline | `timeout`, `Executed` set |
| canceled context | `canceled` |
| malformed or incomplete reply, oversized event | `protocol`, `Executed` set |

`Error.Type` is the API's status string. `RetryAfter` comes from the
`Retry-After` header (seconds or HTTP date) and otherwise from the
`retryDelay` of the error's RetryInfo. An error sent inside a stream after
the reply began is marked `Executed`, so routers do not replay it.

## Not covered

Vertex AI (a different host, path and auth; `WithBearerTokenFunc` and
`WithBaseURL` are the hooks for a later adapter), embeddings, image and audio
generation, batch, the Files API, cached content management, the Live API,
token counting and the OpenAI-compatible endpoint.
