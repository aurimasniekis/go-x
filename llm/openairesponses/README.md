# llm/openairesponses

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/openairesponses.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/openairesponses)

OpenAI Responses API adapter for llm/core: items, function calls, reasoning with sealed encrypted state, structured output, streaming.

It implements `core.Provider` and `core.ModelLister` over plain HTTP with the standard library, so there is no vendor SDK and no dependency beyond [llm/core](../core/README.md). Any server that speaks `POST /responses` works through `WithBaseURL`.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/openairesponses@latest
```

## Usage

```go
c := openairesponses.New(openairesponses.WithAPIKey(os.Getenv("OPENAI_API_KEY")))

req := &core.Request{
    Model:    "some-model",
    System:   []core.Part{core.Text("You are terse.")},
    Messages: []core.Message{core.User("What is 2+2?")},
    Reasoning: &core.ReasoningConfig{Effort: core.EffortLow, Summary: true},
}

resp, err := c.Generate(ctx, req) // complete reply
if err != nil {
    return err // *core.Error: errors.Is(err, core.ErrRateLimited), ...
}
fmt.Println(resp.Text(), resp.Stop, resp.Usage)

for ev, err := range c.Stream(ctx, req) { // streaming
    // core.EventStart, EventPartStart, EventDelta, EventPartStop, EventUsage, EventStop
}
```

Reading the key from the environment is the application's job: the module never reads environment variables. Pass `WithKeyFunc` for rotation or a vault.

What this adapter does, in short:

- **Stateless by default.** It sends `store: false`, asks for encrypted reasoning content whenever `Request.Reasoning` is set (an empty `&core.ReasoningConfig{}` is enough) and replays the reasoning items you keep in the history (`resp.Message()`), so nothing is stored server-side. `WithStateless(false)` switches to stored responses.
- **Nothing is lost silently.** Reasoning and hosted-tool items (web search, code interpreter, anything newer) are kept whole as sealed parts of family `openai-responses`; unknown stream events become `core.EventUnknown`; the non-streaming body is in `Response.Raw`; `Request.Extra` sends any other body field.
- **Honest accounting.** Usage categories the server does not send stay nil, and the adapter states that input includes cached tokens and output includes reasoning tokens. Prices are not shipped: use `core.Pricing`.
- **Classified errors.** HTTP failures become `*core.Error` with a kind, Retry-After and the API's error code; keys never appear in messages. There are no retries: wrap the client with a router or middleware.

## Guides

- [Reasoning and conversation state](docs/reasoning-and-state.md): stateless and stateful modes, sealed items, summaries.
- [Requests, losses and Extra](docs/requests-and-losses.md): what maps to what, what is lost, and how to send fields the package does not model.
- [Errors, streaming and compatible servers](docs/errors-and-servers.md): error kinds, ambiguous failures, stream failures, local and gateway servers.

## Testing

The adapter passes `coretest.Conformance` against an in-process fake server and has golden request bodies and hand-written stream fixtures. Application code can use `coretest.Fake` from llm/core instead of this client.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
