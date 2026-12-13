---
title: Requests, losses and Extra
weight: 20
summary: "How neutral request fields map to the Responses API body, which features are lost, and how to send fields the package does not model."
---

## Mapping

| core | Responses body |
| ---- | -------------- |
| `Request.System` (text parts, joined by a blank line) | `instructions` |
| `Message` with role system or developer | input message item with that role |
| user text, image, document | `input_text`, `input_image`, `input_file` content |
| assistant text and refusal | `output_text` and `refusal` content of an assistant message |
| `PartToolCall` | `function_call` item (`call_id`, `name`, `arguments`) |
| `PartToolResult` | `function_call_output` item; text only is a string, images make it a list |
| `Tool` function | `{"type":"function", ..., "strict": Tool.Strict}` |
| `ToolChoice` | `tool_choice` (`auto`, `none`, `required`, or a named function) |
| `MaxOutputTokens`, `Temperature`, `TopP` | `max_output_tokens`, `temperature`, `top_p` |
| `ResponseFormat` | `text.format` (`json_schema` needs a name; default `response`) |
| `CacheKey`, `ServiceTier`, `User`, `Metadata` | `prompt_cache_key`, `service_tier`, `user`, `metadata` |

`strict` is always sent for function tools because the API's own default is
true, which would reject schemas that are not strict-compatible.
Cache breakpoints (`Part.Cache`) are ignored: OpenAI caches prompts
automatically. Image data and documents are sent as base64 data URLs; a
`Media.FileID` or `URL` is passed through. `ToolResult.IsError` has no wire
field and is not sent: put the error in the result text.

## Losses

| Feature | Severity | Why |
| ------- | -------- | --- |
| `stop` | reject | the API has no stop sequences |
| `top_k`, `seed` | drop | no such parameters |
| `reasoning.budget_tokens` | approximate | mapped to an effort |
| `reasoning.adaptive` | approximate | no adaptive mode |
| `sealed`, `sealed.reasoning` | drop | foreign or unreplayable state |
| `system.<kind>` and parts without media | drop | only text fits |

A reject loss fails the call with a `*core.LossError` before anything is
sent, unless `Request.AllowLosses` is set, in which case the feature is
left out. Other losses are listed in `Response.Losses` (and on the start
event of a stream).

## Extra

`Request.Extra` entries are written into the top level of the body last and
replace generated fields of the same name:

```go
req.Extra = map[string]json.RawMessage{
    "truncation": json.RawMessage(`"auto"`),
    "text":       json.RawMessage(`{"verbosity":"low"}`),
    "include":    json.RawMessage(`["reasoning.encrypted_content","web_search_call.action.sources"]`),
}
```

`text` and `include` replace what the adapter built from `ResponseFormat` and
`Reasoning`, so repeat those parts when you override them. A request that
uses `Extra` is specific to this API.
