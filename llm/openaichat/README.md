# llm/openaichat

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/openaichat.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/openaichat)

OpenAI Chat Completions adapter for [llm/core](../core/README.md), with dialects for OpenAI, DeepSeek, OpenRouter, xAI, Ollama, vLLM and LM Studio.

It implements `core.Provider` and `core.ModelLister` over raw HTTP with the standard library only: no vendor SDK, no third-party dependency. One `Client` serves any endpoint that speaks the Chat Completions wire format; a `Dialect` value captures how that endpoint differs from OpenAI (token-limit field, reasoning knob, accepted fields, key requirement).

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/openaichat@latest
```

## Usage

```go
client, err := openaichat.New(
    openaichat.WithDialect(openaichat.DeepSeek()), // or OpenAI(), OpenRouter(), XAI(), Ollama(), VLLM(), LMStudio()
    openaichat.WithAPIKey(os.Getenv("DEEPSEEK_API_KEY")),
)
if err != nil {
    return err
}

req := &core.Request{
    Model:    "deepseek-chat",
    System:   []core.Part{core.Text("You are terse.")},
    Messages: []core.Message{core.User("What is 2+2?")},
}

resp, err := client.Generate(ctx, req) // complete reply
if err != nil {
    return err // *core.Error: errors.Is(err, core.ErrRateLimited) ...
}
fmt.Println(resp.Text(), resp.Stop, resp.Usage)

for ev, err := range client.Stream(ctx, req) { // streaming
    // start, part_start, delta, part_stop, usage, stop
}
```

Cost is exact and the module ships no prices: `core.Pricing{...}.Cost(resp.Usage)`, or read prices from `client.Models(ctx)` where the endpoint reports them (OpenRouter does).

## Dialects

| Preset | Base URL | Notable behavior |
| ------ | -------- | ---------------- |
| `OpenAI()` | `https://api.openai.com/v1` | `max_completion_tokens`, `reasoning_effort`, developer role, JSON schema, PDF input, cache key, service tier, metadata |
| `DeepSeek()` | `https://api.deepseek.com` | `max_tokens`, `thinking` mode, reasoning replayed as `reasoning_content`, json_object only |
| `OpenRouter()` | `https://openrouter.ai/api/v1` | `max_tokens`, `reasoning` object, `top_k`, provider routing via `OpenRouterRouting`, prices in `Models` |
| `XAI()` | `https://api.x.ai/v1` | `reasoning_effort`, JSON schema |
| `Ollama()` | `http://localhost:11434/v1` | no key, `max_tokens`, JSON schema |
| `VLLM()` | `http://localhost:8000/v1` | no key, `top_k`, JSON schema |
| `LMStudio()` | `http://localhost:1234/v1` | no key, JSON schema |

Any other OpenAI-compatible server works with the zero `Dialect` and `WithBaseURL`, or a preset with a field changed.

## Behavior worth knowing

- **Nothing is lost silently.** A request feature the dialect cannot carry becomes a `core.Loss` on the response; a reject-severity loss fails the call with `*core.LossError` unless `Request.AllowLosses` is set. Unknown response fields stay in `Response.Raw` and `Event.Raw`; unknown stream chunks become `core.EventUnknown`.
- **Usage is unknown, not zero.** Categories the server did not report are nil. Cached and reasoning tokens are reported inside the input and output totals.
- **Ambiguous failures are never retried.** An HTTP error the server answered has `Executed` false; a timeout or broken stream after the request was sent has it true. This module does not retry at all.
- **No built-in idle timeout.** Bound calls with the context, or give `WithHTTPClient` a client with `ResponseHeaderTimeout`.

## Guides

- [Dialects](docs/dialects.md): choosing, customizing and extending a dialect.
- [Reasoning](docs/reasoning.md): how reasoning settings and reasoning text map for each dialect.
- [Errors, losses and streaming](docs/errors-and-streaming.md): error kinds, retry hints, losses and stream details.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
