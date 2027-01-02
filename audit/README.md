# audit

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/audit.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/audit)

Audit events for Go services: who did what, to what, with which outcome,
through which request. A storage-neutral `Event`, context helpers for the
actor and request metadata, a `Recorder` hook that completes and checks
events, and sinks: `slog` (plain or Elastic Common Schema keys) and
in-memory, with a conformance suite for your own sinks. Standard library
plus the go-x `ulid` module.

## Install

```sh
go get github.com/aurimasniekis/go-x/audit@latest
```

## Usage

Create one `Recorder` at startup:

```go
logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
rec := audit.New(audit.NewSlogSink(logger), audit.WithLogger(logger))
```

Put the actor and request metadata on the context in middleware:

```go
ctx = audit.WithMeta(ctx, audit.Meta{RequestID: reqID, IP: clientIP, Via: "http"})
ctx = audit.WithActor(ctx, audit.Actor{Kind: audit.KindUser, ID: user.ID, Name: user.Name})
```

Record actions where they happen:

```go
err := rec.Record(ctx, audit.Event{
    Action:  "project.delete",
    Target:  audit.Target{Kind: "project", ID: p.ID},
    Outcome: audit.OutcomeDenied,
    Reason:  "not_owner",
})
```

The recorder sets a ULID, the time (UTC), the outcome (success when
empty), the actor and metadata from the context, and writes:

```json
{"time":"2026-01-02T03:04:05Z","level":"INFO","msg":"audit","audit":{"id":"01KE...","action":"project.delete","outcome":"denied","reason":"not_owner","actor":{"kind":"user","id":"u-1","name":"alice"},"target":{"kind":"project","id":"p-7"},"meta":{"request_id":"req-1","ip":"203.0.113.9","via":"http"}}}
```

## Behavior

- **Checks**: an event needs an action without spaces or control
  characters, a known outcome (`success`, `failure`, `denied`), a time
  between 1970 and the year 10889, and JSON-encodable details; otherwise
  `Record` returns `ErrInvalidEvent` and no sink sees it.
- **Details** are copied, passed through an optional filter
  (`WithDetailsFilter`, for masking secrets) and replaced by
  `{"_audit_truncated":N}` above 8 KiB (`WithMaxDetailsBytes`); the reserved
  key is rejected in your own details. Other text fields are cut to 1 KiB
  (`WithMaxFieldBytes`).
- **Record or Emit**: `Record` returns write errors so an action that must
  not go unaudited can fail; `Emit` logs them and fits
  `func(context.Context, audit.Event)` hooks.
- **Actor attributes**: besides kind, ID and name, an `Actor` has optional
  `Via`, `Run` and `Channel` strings; they are written by every sink.
- **Transactions**: `Recorder.RecordTx(ctx, q, e)` writes in the caller's SQL
  transaction through a `TxSink` (`WriteTx(ctx, q Querier, e)`), so the
  event commits or rolls back with the change. A sink without `WriteTx`
  gives `ErrTxUnsupported`, as does `SlogSink`: a log line cannot be rolled back.
  `MemorySink` (for tests, recorded at once) and `Tee` of such sinks support it.
- **Own storage**: implement `Sink` (and `TxSink` for SQL) and check it
  with `audittest.Run`, or use `Prepare` and store the event yourself.
- **slog**: one record per event, at its time, written whatever the
  handler's minimum level. `WithECS` switches to ECS field names.
- **Tamper evidence**: the separate [auditchain](../auditchain) module stores
  events in SQLite as a SHA-256 hash chain, so edits, deletions and reorderings
  are found by `Store.Verify`; see [Tamper evidence](docs/tamper-evidence.md).

## Guides

- [Recording events](docs/recording.md): the event model, context,
  outcomes, details and errors.
- [Sinks](docs/sinks.md): slog and ECS output, tests, your own storage and
  the conformance suite.
- [Tamper evidence](docs/tamper-evidence.md): what the `auditchain` hash chain
  gives, what it does not, and how to keep events intact.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
