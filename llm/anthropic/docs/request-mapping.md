---
title: Request mapping
weight: 10
summary: "How each core.Request field becomes a Messages API field, and which features are reported as losses."
---

Every `core.Request` is translated by `Generate` and `Stream` alike. Features the API cannot carry are reported in `Response.Losses` (and on the start event of a stream); only a reject-severity loss stops the call, and `Request.AllowLosses` lets it through.

| core | Messages API | Notes |
| ---- | ------------ | ----- |
| `Model` | `model` | |
| `MaxOutputTokens` | `max_tokens` | Required by the API. Default 8192, change it with `WithDefaultMaxTokens`. |
| `System`, system and developer messages | `system` (text blocks) | Messages that appear after the conversation began are moved up (approximate loss). Non-text parts are dropped (loss). |
| `Messages` | `messages` | `tool` role becomes `user`. Consecutive same-role messages merge. Empty text is skipped. |
| text, refusal parts | `text` blocks | |
| image, document parts | `image`, `document` blocks | Bytes are base64, `URL` becomes a URL source, `FileID` a file source (needs the files beta, see [compatible endpoints](compatible-endpoints.md)). A `text/plain` document is sent as a text source. |
| tool call, tool result parts | `tool_use`, `tool_result` | Call IDs are rewritten to letters, digits, `_` and `-` the same way in calls and results (approximate loss). Invalid argument JSON is sent as `{}` (loss). |
| `Tools` | `tools` | A function tool without `Parameters` gets an empty object schema. A builtin tool sends its `Raw` JSON as is. |
| `ToolChoice` | `tool_choice` | auto, none, required (`any`) and tool (`tool` with a name). Newer models reject forced choices; the API reports that as an invalid request. |
| `ParallelToolCalls` false | `disable_parallel_tool_use` | |
| `Temperature`, `TopP`, `TopK`, `Stop` | same, `stop_sequences` | Sent as given; the API decides which models accept them. With any thinking on (adaptive or budgeted), temperature and top_k are dropped (loss). |
| `Seed` | none | Dropped (loss). |
| `ResponseFormat` json_schema | `output_config.format` | `json_object` has no equivalent: reject loss. |
| `Reasoning` | `thinking`, `output_config.effort` | See [thinking](thinking-and-sealed-state.md). |
| `User`, `Metadata["user_id"]` | `metadata.user_id` | Other metadata keys are dropped (loss). |
| `ServiceTier` | `service_tier` | |
| `CacheKey` | none | A hint without equivalent; ignored silently. |
| `Extra` | top-level fields | Sent as is and override generated fields of the same name, except `stream`. |

Responses: text, thinking and tool-use blocks become parts; the stop reasons map as end_turn, max_tokens (also `model_context_window_exceeded`), stop_sequence, tool_use, pause_turn and refusal, and anything else is `StopUnknown`. Usage categories appear only when the API sends them: `Input` excludes cache tokens (`InputIncludesCache` false) and `Output` includes thinking tokens (`OutputIncludesReasoning` true; `Reasoning` is never set). `Response.Raw` keeps the body for fields this module does not model, such as citations. `RateLimits` is filled from the `anthropic-ratelimit-requests-*` and `anthropic-ratelimit-tokens-*` headers.
