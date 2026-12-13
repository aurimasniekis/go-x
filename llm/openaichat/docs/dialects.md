---
title: Dialects
weight: 10
summary: "Choose a preset, change a field for a nearly compatible server, and send fields the adapter does not model."
---

OpenAI-compatible servers agree on the wire format and disagree on details.
A `Dialect` is a plain value holding those details; `WithDialect` gives it
to a `Client`.

## Choose a preset

```go
openaichat.New(openaichat.WithDialect(openaichat.OpenRouter()), openaichat.WithAPIKey(key))
```

The presets are `OpenAI`, `DeepSeek`, `OpenRouter`, `XAI`, `Ollama`, `VLLM`
and `LMStudio`. Each sets the default base URL, whether a key is required
and the fields below. `DialectByName("deepseek")` looks a preset up by name
for configuration-driven programs.

## Customize

Copy a preset and change what differs. A hosted service that copies OpenAI
but expects `max_tokens`:

```go
d := openaichat.OpenAI()
d.Name = "example-host"
d.BaseURL = "https://llm.example.com/v1"
d.LegacyMaxTokens = true
d.PromptCacheKey, d.ServiceTier, d.Metadata = false, false, false
```

`Name` becomes `Client.Name()` and the `Provider` of every error, so
several clients of one dialect stay distinguishable.

| Field | Effect |
| ----- | ------ |
| `LegacyMaxTokens` | send `max_tokens` instead of `max_completion_tokens` |
| `Reasoning` | how `ReasoningConfig` is written (see [Reasoning](reasoning.md)) |
| `ReasoningHistoryField` | assistant field that carries earlier reasoning text back, such as `reasoning_content` |
| `ModelsPath` | model listing path under the base URL, default `/models` |
| `RequireKey` | fail before any network traffic when no key is set |
| `DeveloperRole` | send `RoleDeveloper` as `developer` instead of `system` |
| `JSONSchema`, `Documents`, `TopK` | accept the json_schema format, PDF file parts, `top_k` |
| `PromptCacheKey`, `ServiceTier`, `Metadata` | send those request hints |
| `NoStreamUsage` | do not ask for usage in streams, for servers that reject `stream_options` |

A request that uses something the dialect lacks is not sent wrongly: it gets
a loss (see [Errors, losses and streaming](errors-and-streaming.md)).

## Keys, headers and clients

`WithAPIKey` sets a fixed key; `WithKeyFunc` fetches one per call for
rotation or a vault and takes precedence. The key is sent as a bearer token (formatting or logging a `Client` shows `[redacted]`, never the key)
and never appears in errors or logs. `WithHeaders` adds static headers, for
example OpenRouter attribution:

```go
openaichat.WithHeaders(http.Header{
    "HTTP-Referer": {"https://example.com"},
    "X-Title":      {"My app"},
})
```

Headers the adapter sets itself (`Authorization`, `Content-Type`,
`Accept`) win. `WithHTTPClient` supplies the HTTP client; the default has
no timeout, because streams run long, and does not follow redirects.

## Fields the adapter does not model

`Request.Extra` is sent as top-level body fields and overrides anything the
adapter generated under the same key. OpenRouter's provider preferences:

```go
req.Extra = map[string]json.RawMessage{
    "provider": openaichat.OpenRouterRouting(openaichat.Routing{
        Order: []string{"example-a"}, DataCollection: "deny",
    }),
}
```

A request with `Extra` is specific to the servers that understand it.
