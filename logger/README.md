# logger

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/logger.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/logger)

Build the process `log/slog` logger the same way in every service, and carry
correlation attributes (request ID, job name, trace IDs) through
`context.Context`. Standard library plus the `redact` sibling module; slog's default key names unless you
ask for Elastic Common Schema (ECS).

## Install

```sh
go get github.com/aurimasniekis/go-x/logger@latest
```

## Usage

```go
log, level, err := logger.New(os.Stderr,
    logger.Config{Level: cfg.LogLevel, Format: cfg.LogFormat}, // "info", "json"
    logger.WithService("billing", version),
)
if err != nil { // errors.Is(err, logger.ErrInvalidLevel / ErrInvalidFormat)
    return err
}
slog.SetDefault(log)
level.Set(slog.LevelDebug) // change the level at run time

// In a middleware: every record logged with this ctx carries the request ID,
// at the top level, even from a logger that has opened a group.
ctx = logger.WithAttrs(ctx, slog.String("request_id", id))
log.InfoContext(ctx, "charge created", "amount", 1200)
```

- `Config` takes plain strings; the zero value is level `info`, format `json`.
  `ParseLevel` accepts `debug`, `info`, `warn`, `warning`, `error` (any case,
  with an optional offset like `debug-2`); an unknown name is an error.
- `WithRedactor` (from the `redact` module), `WithReplaceAttr`, `WithECS` and
  `WithTraceIDs` are options.
- `ParseLevelLenient` and `WithLenientLevel` map an unknown level to `info`.
- `WithErrorKey("error.message")` renames the attribute made by `Err`;
  `WithMaxCorrelationLen(128)` caps context and trace values at 128 bytes on a
  UTF-8 boundary.
- `Discard()` and `Err(err)` cover tests and the standard error attribute.

New does not write to stdout or stderr on its own and does not set the slog
default: choose the writer and call `slog.SetDefault` yourself.

See the [guides](docs/) for correlation, ECS and redaction, and the
[examples](example_test.go).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
