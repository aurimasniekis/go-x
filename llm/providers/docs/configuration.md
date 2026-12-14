---
title: Presets and configuration
weight: 10
summary: Open presets by name, load providers from YAML or JSON, override URLs and headers, and add compatible endpoints.
---

## Open a preset

`providers.Names()` lists what `providers.Open` accepts. `Open` returns a
`core.Provider`; wrap several in an `llm/router` router for retries and
fallback.

```go
p, err := providers.Open("openrouter",
    providers.WithKeyFromEnv(),
    providers.WithHeader("X-Title", "my-app"))
```

Errors match `providers.ErrUnknownProvider` for an unknown name and
`providers.ErrMissingKey` when `WithKeyFromEnv` finds an empty variable.

## Load providers from a file

`Config` has JSON and YAML tags and no secret fields:

```yaml
providers:
  - preset: deepseek
  - name: together
    kind: openai-chat
    base_url: https://api.together.example/v1
    key_env: TOGETHER_API_KEY
  - name: corp-claude
    kind: anthropic
    base_url: https://llm-gateway.example
```

Decode each entry into a `providers.Config` and call `providers.FromConfig`
with the key option your application uses. A `preset` entry starts from the
built-in values; other fields override them.

Kinds: `anthropic`, `openai-chat`, `openai-responses` and `gemini`. For
`openai-chat`, `dialect` picks provider quirks (`openai`, `deepseek`,
`openrouter`, `xai`, `ollama`, `vllm`, `lmstudio`); without one the
generic dialect needs a `base_url`. Kind is case-insensitive. Gemini and Jev cannot carry static headers, and the
gemini kind is always named `gemini`. `FromConfig` rejects a base URL that is not
absolute http or https, a malformed header and a `kind` that differs from the
`preset`'s with `ErrInvalidConfig`. A config file is trusted input; see
[keys](keys.md).

## Provider:model references

`providers.Parse("ollama:llama3:8b")` returns `"ollama"` and `"llama3:8b"`.
Parse does not check the provider; look it up in your own config first.

## Jev

Jev is a decision model, not a chat model, so it is not part of `Names` and
`Open` returns `ErrNotChatProvider` for it. Use
`providers.OpenJev(ctx, providers.WithKeyFromEnv())` to get a `*jev.Client`.
