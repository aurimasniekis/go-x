---
title: Keys and secrets
weight: 20
summary: Where API keys come from, which source wins, and what happens with no key.
---

A `Config` never holds a key. Keys are supplied with options, in this order
of precedence:

1. `providers.WithKeyFunc(f)`: called before every request (rotation,
   vaults). `OpenJev` calls it once, when the client is built.
2. `providers.WithAPIKey(k)`: a static key.
3. `providers.WithKeyFromEnv()`: reads the variable named by the config's
   `KeyEnv` once, at build time. Presets that need no key (`ollama`,
   `vllm`, `lmstudio`) name none, so the option does nothing for them.

If none is given, no credential is sent. That suits local servers and
gateways that authenticate otherwise; for hosted APIs the first request
fails with an authentication error (`core.ErrAuthentication`).

A config file is trusted input: `key_env` together with `base_url` lets a
file send any environment variable to any host when `WithKeyFromEnv` is on.
Do not load configs from untrusted sources, or build them without
`WithKeyFromEnv`.

An empty variable with `WithKeyFromEnv` fails at build time with
`providers.ErrMissingKey`, so a misconfigured deployment fails at startup.
For tests, `providers.WithEnv` replaces `os.Getenv`. The adapters never put
a key in errors, `String()` or log output.
