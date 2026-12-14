---
title: Using the Gemini adapter
weight: 10
summary: "Authentication, one-shot and streaming calls, tool loops, structured output, thinking, model listing, errors and testing without the network."
---

The adapter is a `core.Provider`: everything in the llm/core guides (data
model, errors and streaming, cost and capabilities) applies. This page
covers what is specific to Gemini.

## Create a client

```go
client, err := gemini.New(gemini.WithAPIKey(os.Getenv("GEMINI_API_KEY")))
```

`New` returns an error matching `gemini.ErrInvalidOption` for a bad option
(a relative base URL, a nil function). The defaults:

| Option | Default |
| ------ | ------- |
| `WithBaseURL` | `https://generativelanguage.googleapis.com` |
| `WithAPIVersion` | `v1beta` |
| `WithHTTPClient` | a client that does not follow redirects and has no overall timeout |
| `WithStreamIdleTimeout` | five minutes; `0` disables it |
| `WithMaxEventSize` | 16 MiB per stream event |
| `WithClock` | `time.Now` (only used to read an HTTP-date `Retry-After`) |
| `WithLogger` | none; the adapter logs nothing, and never credentials or content |

Use contexts for deadlines: a stream can legitimately run for minutes.

## Credentials

- `WithAPIKey(key)` sends `x-goog-api-key`.
- `WithKeyFunc(f)` calls `f(ctx)` for every HTTP call, for rotation or a
  vault. It wins over `WithAPIKey`.
- `WithBearerTokenFunc(f)` sends `Authorization: Bearer <token>` instead of
  an API key. Use it with credentials from a Google auth library without
  this module depending on one; `f` is where the token is refreshed. It wins
  over the other two.

A failing function fails the call with an authentication error before
anything is sent. Without any credential the adapter sends none (useful
behind a proxy that adds its own). Keys and tokens are scrubbed from every
error message.

## One-shot and streaming calls

`Generate` makes one `generateContent` call. `Stream` makes a
`streamGenerateContent?alt=sse` call and yields `core.Event` values; breaking
out of the loop cancels the request. `core.Collect(client.Stream(ctx, req))`
folds a stream into a response.

Text arrives as the API sends it. Gemini sends a function call whole, so a
tool-call part is a start, one delta holding all the arguments, and a stop.
A reply that ends without a finish reason fails with a protocol error whose
`Executed` is set: part of the work may have been done.

## Tool loops

```go
resp, _ := client.Generate(ctx, req)
for _, call := range resp.ToolCalls() {
    result := run(call) // your code
    req.Messages = append(req.Messages, ...)
}
```

Append `resp.Message()` (it keeps the sealed thought signatures) and a
`core.RoleTool` message of `core.ToolResultText(call.ID, text, isError)`
parts, then call again. Gemini identifies a result by function name, so the
adapter looks the name up from the call with that ID in the earlier
messages; a result for an unknown call is an invalid request. A result whose
text is a JSON object is sent as that object, other text as
`{"output": text}`, and an error as `{"error": text}`.

Provider-hosted tools (Google Search, code execution) go in a `core.Tool`
of kind `ToolBuiltin` whose `Raw` is the tool object, for example
`{"googleSearch": {}}`. Gemini may refuse to combine them with function
declarations on some models; that comes back as an API error.

## Structured output

```go
req.ResponseFormat = &core.ResponseFormat{Kind: core.FormatJSONSchema, Schema: schema}
resp, _ := client.Generate(ctx, req)
v, err := core.DecodeJSON[MyType](resp)
```

The schema is sent as `responseJsonSchema` (full JSON Schema) with
`responseMimeType: application/json`.

## Thinking

`ReasoningConfig` becomes `generationConfig.thinkingConfig`:

| Setting | Wire |
| ------- | ---- |
| `Enabled: false` | `thinkingBudget: 0` |
| `BudgetTokens: n` | `thinkingBudget: n` |
| `Adaptive: true` | `thinkingBudget: -1` (the model decides) |
| `Effort` none, minimal, low, medium, high, xhigh | 0, 512, 2048, 8192, 16384, 32768 |
| `Summary: true` | `includeThoughts: true` |

The first matching row wins, in that order. An effort is an approximation, so
the response carries an approximate `reasoning.effort` loss; an explicit
budget does not. Some models cannot disable thinking or accept a given
budget; the API's error is returned unchanged.

Thought summaries are `PartReasoning` parts (marked `Summary`). Thinking
tokens are reported in `Usage.Reasoning`, outside `Usage.Output`, which is
what `Pricing.Cost` expects (`OutputIncludesReasoning` is false).

## Models

`client.Models(ctx)` lists the models that support `generateContent` with
their display name, input and output limits, streaming support and whether
they think. Everything else stays `core.Unknown` and no price is reported;
supply prices yourself with `core.Pricing`.

## Testing your code

Code that depends on `core.Provider` can use `coretest.NewFake`. To test the
adapter's own wire behavior, point `WithBaseURL` at an `httptest` server, as
this module's tests do.
