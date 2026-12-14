# llm/providers

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/providers.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/providers)

The one generic client entry point of the `llm` family: named presets and a
serialisable config that open any supported provider as a `core.Provider`.
Adapters speak wire protocols; this module knows base URLs, key variables and
dialects, so a caller writes `providers.Open("deepseek", ...)` instead of
choosing and wiring an adapter.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/providers@latest
```

## Usage

```go
p, err := providers.Open("deepseek", providers.WithKeyFromEnv()) // DEEPSEEK_API_KEY
if err != nil {
    return err
}
resp, err := p.Generate(ctx, &core.Request{
    Model:    "deepseek-chat",
    Messages: []core.Message{core.User("Hello")},
})
```

`providers.Parse("deepseek:deepseek-chat")` splits a `provider:model`
reference. `providers.FromConfig` builds a provider from a `Config` that
applications can load from YAML or JSON and that never holds a secret.

| Preset | Protocol | Key variable |
| ------ | -------- | ------------ |
| `openai` | Responses API | `OPENAI_API_KEY` |
| `openai-chat` | Chat Completions | `OPENAI_API_KEY` |
| `anthropic` | Messages API | `ANTHROPIC_API_KEY` |
| `gemini` | generateContent | `GEMINI_API_KEY` |
| `deepseek` | Chat Completions | `DEEPSEEK_API_KEY` |
| `deepseek-anthropic` | Messages API | `DEEPSEEK_API_KEY` |
| `openrouter` | Chat Completions | `OPENROUTER_API_KEY` |
| `xai` | Chat Completions | `XAI_API_KEY` |
| `ollama`, `vllm`, `lmstudio` | Chat Completions (local) | none |
| `jev` | Jev decision API, via `OpenJev` | `JEV_API_KEY` |

No price or capability data is shipped.

## Guides

- [Presets and configuration](docs/configuration.md): load providers from a
  config file, override URLs and headers, and add your own compatible endpoint.
- [Keys and secrets](docs/keys.md): static keys, environment variables and
  key functions.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
