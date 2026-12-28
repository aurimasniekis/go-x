# llm/anthropic

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/anthropic.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/anthropic)

Anthropic Messages API adapter for llm/core: generate and stream replies, tools, thinking, prompt caching, model listing and classified errors, over raw HTTP.

`anthropic.Client` implements `core.Provider` (`Generate`, `Stream`) and `core.ModelLister` (`Models`) for the Messages API, written with the standard library only: no vendor SDK. It also serves Anthropic-compatible endpoints. Applications code against `llm/core`; this module is the one place that knows the Messages wire format.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/anthropic@latest
```

## Usage

```go
c := anthropic.New(anthropic.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")))

resp, err := c.Generate(ctx, &core.Request{
    Model:    "claude-opus-5-5",
    System:   []core.Part{core.Text("You are terse.")},
    Messages: []core.Message{core.User("Say hello.")},
})
if err != nil {
    var ce *core.Error
    if errors.As(err, &ce) && ce.Kind == core.ErrorKindRateLimited {
        // wait ce.RetryAfter
    }
    return err
}
fmt.Println(resp.Text(), resp.Usage.Output)

// Streaming: events as they arrive; breaking out cancels the request.
for ev, err := range c.Stream(ctx, req) {
    if err != nil { return err }
    if ev.Kind == core.EventDelta { fmt.Print(ev.Delta) }
}
```

- A `Client` is safe for concurrent use and never prints, logs or returns your API key. `WithKeyFunc` fetches the key per request for rotation.
- `New` never fails; an invalid option makes every call return an error that matches `ErrInvalidOption`.
- Nothing retries inside the client. Failures carry `Kind`, `RetryAfter` and `Executed` (the request may have been processed) so a router, or your own loop, can decide.
- Tests can swap in `coretest.Fake`; this module's own tests run `coretest.Conformance` against a fake HTTP server.

## What it does with a request

System prompts and mid-conversation system messages are merged into `system`. Consecutive messages of one role are merged. Tool results go first in a user message. Thinking blocks with their signatures, redacted thinking and every block type this module does not model (server tool use and results, for example) come back as `core.Part` values (`PartReasoning` and `PartSealed`, family `anthropic`) and replay byte for byte, so multi-turn thinking and server tools keep working through `Response.Message()`. Anything the API cannot carry becomes a `core.Loss` on the response; the one reject-level case (`json_object` response format) fails the call unless `Request.AllowLosses` is set.

## Guides

- [Request mapping](docs/request-mapping.md): how every `core.Request` field is sent, and which features become losses.
- [Thinking and sealed state](docs/thinking-and-sealed-state.md): reasoning settings, signatures, redacted thinking and server tool blocks.
- [Prompt caching](docs/prompt-caching.md): cache breakpoints, TTLs and what is normalized.
- [Errors and retries](docs/errors-and-retries.md): error kinds, Retry-After, ambiguous failures and idle timeouts.
- [Compatible endpoints and credentials](docs/compatible-endpoints.md): base URL, name, headers, betas, key functions and the HTTP client.

## Stability

This module is pre-1.0: minor releases may change the API, and every change is listed in the [changelog](CHANGELOG.md).
