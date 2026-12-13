# llm/gemini

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/gemini.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/gemini)

Gemini API adapter for llm/core: generateContent and streamGenerateContent over raw HTTP, with thinking, tools, structured output and sealed thought signatures.

It implements `core.Provider` and `core.ModelLister`, so code written against `llm/core` (or a router around it) can use Gemini like any other provider. It needs only the standard library and `llm/core`: no Google SDK, no cloud auth libraries.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/gemini@latest
```

## Usage

```go
client, err := gemini.New(gemini.WithAPIKey(os.Getenv("GEMINI_API_KEY")))
if err != nil {
    return err
}

resp, err := client.Generate(ctx, &core.Request{
    Model:    "gemini-2.5-flash",
    System:   []core.Part{core.Text("You are terse.")},
    Messages: []core.Message{core.User("What is 2+2?")},
})
if errors.Is(err, core.ErrRateLimited) {
    // see the *core.Error: RetryAfter, Retryable()
}
fmt.Println(resp.Text(), resp.Stop)

for ev, err := range client.Stream(ctx, req) { // streaming
    // ev.Kind: start, part_start, delta, part_stop, usage, stop, unknown
}
```

- **Auth:** `WithAPIKey`, `WithKeyFunc` (per request) or `WithBearerTokenFunc` (OAuth token). Other options: `WithBaseURL`, `WithAPIVersion` (default `v1beta`), `WithHTTPClient`, `WithLogger`, `WithClock`, `WithMaxEventSize`, `WithStreamIdleTimeout`.
- **Tools:** function tools with JSON Schema, tool choice, provider-hosted tools through `core.Tool.Raw`. Gemini sends no call IDs; the adapter makes stable ones.
- **Structured output:** `core.ResponseFormat` becomes `responseMimeType` and `responseJsonSchema`; decode with `core.DecodeJSON`.
- **Thinking:** `core.ReasoningConfig` becomes a thinking budget; thought summaries are reasoning parts; thought signatures are sealed parts that go back with the history.
- **Nothing lost silently:** unsupported request features become `core.Loss` values; `Response.Raw` keeps the whole body; `Request.Extra` sends any other field.

## Guides

- [Using the Gemini adapter](docs/using-gemini.md): authentication, streaming, tools, structured output, thinking, models and testing.
- [How requests and replies are mapped](docs/mapping.md): the exact translation, losses, errors and what is out of scope.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
