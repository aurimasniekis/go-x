# llm/core

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/core.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/core)

Provider-neutral LLM vocabulary: request, message, part, tool, response and stream types, the `Provider` interface, `Collect`, `Requirements`, exact cost, an SSE reader and a fake provider with a conformance suite.

This module has no network code and no dependencies beyond the standard library. Provider modules (one per wire protocol) implement `core.Provider`; applications and routers depend only on this module.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/core@latest
```

## Usage

Build a request, call any `core.Provider`, fold or iterate the reply:

```go
req := &core.Request{
    Model:    "some-model",
    System:   []core.Part{core.Text("You are terse.")},
    Messages: []core.Message{core.User("What is 2+2?")},
}

resp, err := provider.Generate(ctx, req) // complete reply
if errors.Is(err, core.ErrRateLimited) {
    var ce *core.Error
    errors.As(err, &ce)
    // wait ce.RetryAfter, or fail over
}
if err != nil {
    return err
}
fmt.Println(resp.Text(), resp.Stop)

for ev, err := range provider.Stream(ctx, req) { // streaming
    // ev.Kind: start, part_start, delta, part_stop, usage, stop, unknown
}
resp, err = core.Collect(provider.Stream(ctx, req)) // or fold a stream
```

Cost is exact: `core.Pricing{Input: "3", Output: "15"}.Cost(resp.Usage)` returns an integer count of 1e-10 currency units. The module ships no price or capability data.

## Packages

| Package | Purpose |
| ------- | ------- |
| `core` | Types, `Provider`, `Collect`, `Requirements`, errors, usage and cost |
| `core/sse` | Bounded Server-Sent Events reader for adapter authors |
| `core/coretest` | Scriptable fake provider and the conformance suite for adapters |

## Guides

- [Data model](docs/data-model.md)
- [Errors and streaming](docs/errors-and-streaming.md)
- [Cost and capabilities](docs/cost-and-capabilities.md)
- [Writing an adapter](docs/writing-an-adapter.md)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
