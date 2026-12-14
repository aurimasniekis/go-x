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
`WithReplaceAttr` applies; compose several functions yourself. `WithReplaceAttr` rules match by key only, so a secret embedded in a message or
an error string is not touched by them; `WithRedactor` also masks by value
shape there. Redaction is a safety net, not a substitute for not logging
secrets.

## Error key and lenient levels

`WithErrorKey("error.message")` writes the top-level attribute made by `Err`
under that key, with or without `WithECS`; attributes inside groups keep
`error`. For levels read from a flag or environment, `ParseLevelLenient(s)`
returns info for an unknown name, and `WithLenientLevel()` does the same inside
`New` instead of returning `ErrInvalidLevel`; `ParseLevel` stays strict.

## Cost and caveats

- Inside a group (`WithGroup`), a record that has context attributes or trace
  IDs rebuilds the handler chain, so those attributes stay at the top level.
  Measured: about 0.9 µs and 12 allocations with one `With` attribute, about
  2.7 µs and 37 allocations with ten, and about 11 µs and 52 allocations with
  ten plus a redactor, because the `With` attributes run through the redactor
  and `WithReplaceAttr` again on every record. The chain is not cached:
  contexts differ per request, so a cache would rarely hit. Without groups,
  context attributes cost about 1 µs and one allocation; without context
  attributes, nothing extra. `LogValuer`s passed to `With` are resolved once,
  when `With` is called, in both paths. Run `BenchmarkHandle` to measure.
- Context attributes come after the record's own attributes on a flat logger and
  before the `With` attributes inside a group.
- A context attribute named `error` next to `logger.Err` produces two
  `error` keys (`error.message` with `WithECS`); slog does not deduplicate.
