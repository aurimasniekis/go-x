---
title: Logging with slog
weight: 10
summary: "How to plug a Redactor into slog, combine it with your own ReplaceAttr, hide values by key or group, and keep numbers visible."
---

A [`Redactor`](../redactor.go) is built to be the `ReplaceAttr` function
of a `slog` handler. Every attribute the handler writes passes through it,
including the message and attributes added with `Logger.With`.

## Plug it in

```go
r := redact.New()
log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
    ReplaceAttr: r.ReplaceAttr,
}))
```

Create the Redactor once at startup and share it: it is safe for concurrent
use, and secrets registered later with `Add` apply to every logger that uses
it.

## Combine with your own ReplaceAttr

When you also rename keys or format times, call the Redactor last, so it
sees the final key:

```go
ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
    if a.Key == slog.TimeKey && len(groups) == 0 {
        a.Value = slog.TimeValue(a.Value.Time().UTC())
    }
    return r.ReplaceAttr(groups, a)
},
```

`ReplaceAttr` passes the top-level `time`, `level` and `source`
attributes through unchanged only when they hold what slog itself writes
there (a time, a `slog.Level`, a `*slog.Source`). A user attribute that
happens to use one of those keys, such as `"source", "postgres://..."`, is
masked like any other. It never removes an attribute.

## What gets hidden

For each attribute, the Redactor looks at its key and at the names of the
groups it is in:

| Attribute | Output |
| --------- | ------ |
| `"password", "hunter2"` | `"password":"[REDACTED]"` |
| `"clientSecret", "x"` | `"clientSecret":"[REDACTED]"` |
| `"token_count", 3` | `"token_count":3` (a number under a key that only contains a sensitive word) |
| `"pin", 1234` | `"pin":"[REDACTED]"` (exact keys hide every value) |
| `slog.Group("credentials", "user", "bob")` | `"credentials":{"user":"[REDACTED]"}` |
| `"err", err` with a bearer token in its text | the error text with the token masked |
| `"url", "https://h/cb?code=abc"` | `"url":"https://h/cb?code=[REDACTED]"` |

Values under keys that are not sensitive are scanned like free text (see
[free text and errors](text.md)): strings, the message and errors.

Structured values are walked, key-aware, down to 8 levels:

| Value | Output |
| ----- | ------ |
| `map[string]string{"password": "hunter2"}` | `{"password":"[REDACTED]"}` |
| a struct with a `Password` field (or `json:"password"`) | `{"Password":"[REDACTED]"}` |
| `[]any{map[string]any{"token": "x"}}` | `[{"token":"[REDACTED]"}]` |
| `http.Header{"Authorization": {"Bearer ..."}}` | `{"Authorization":"[REDACTED]"}` |
| `[]byte("password=hunter2")` | `"password=[REDACTED]"` |

Only exported struct fields are visible (as to `encoding/json`). A value
is replaced only when masking changed something, and then by plain
`map[string]any` and `[]any` copies; otherwise it keeps its own
encoding. Containers nested deeper than 8 levels are hidden whole.

The walk never calls `String`, `Format`, `MarshalJSON` or
`MarshalText`, only `Error` on errors. A value whose type marshals itself
(such as `time.Time`, or your own type with a `MarshalJSON`) is left as it
is, so make such a type a [`Secret`](../secret.go) or a `slog.LogValuer`
if it can hold secrets. A secret held in a type that is not a map, struct,
slice or string is not seen.

The rules behind the key matching, and how to change them, are in
[rules and defaults](rules.md).

## Hide a value whatever its key

Keys are a heuristic. When you know a value is secret, make the type say so:

```go
log.Info("issued", "session", redact.NewSecret(sessionID))
// "session":"[REDACTED]"
```

[`Secret`](../secret.go) implements `slog.LogValuer`, so it is hidden even
by handlers without a `ReplaceAttr`.

## Other handlers

`ReplaceAttr` only runs in handlers that call it, such as the standard
`slog.JSONHandler` and `slog.TextHandler`. With a handler that does not
support it, wrap secrets in `Secret` and mask error text with `Text`
before logging.
