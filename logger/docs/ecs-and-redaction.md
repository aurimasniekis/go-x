---
title: ECS key names and redaction
weight: 20
summary: "Switch the built-in keys to Elastic Common Schema names, and rewrite or drop attributes (secrets, personal data) before they are written."
---

## ECS keys

By default the keys are slog's: `time`, `level`, `msg`. `WithECS()` renames
the top-level built-ins:

| slog | ECS |
| ---- | --- |
| `time` | `@timestamp` |
| `level` (`INFO`) | `log.level` (`info`) |
| `msg` | `message` |
| `error` (from `logger.Err`) | `error.message` |
| service, version (`WithService`) | `service.name`, `service.version` |
| trace and span ID (`WithTraceIDs`) | `trace.id`, `span.id` |

Attributes inside groups are not renamed.

## Redaction

`WithRedactor(*redact.Redactor)` masks secrets by key name and by value shape
(bearer tokens, URL passwords, API key prefixes) in attributes and the
message, using the redact module; a `&redact.Redactor{}` has the
default rules. It runs first, so `WithReplaceAttr` and ECS never see the secret.

For custom rules, `WithReplaceAttr` has the signature of `slog.HandlerOptions.ReplaceAttr` and
runs on every attribute, including those added with `With` and by context
attributes, before the ECS renaming:

```go
secret := map[string]bool{"password": true, "token": true, "authorization": true}

logger.WithReplaceAttr(func(groups []string, a slog.Attr) slog.Attr {
    if secret[strings.ToLower(a.Key)] {
        return slog.String(a.Key, "[redacted]")
    }
    return a
})
```

Return an attribute with an empty key to drop it. Only the last
`WithReplaceAttr` applies; compose several functions yourself. Redaction by
key is a safety net, not a substitute for not logging secrets: values that are
only embedded in a message or an error string are not touched.
