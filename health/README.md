# health

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/health.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/health)

Liveness and readiness for HTTP services: named checks with timeouts,
required and optional severities, caching and a shutdown state, JSON
handlers, directory and disk-space checks, and a probe for the
healthcheck command of an image without curl. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/health@latest
```

## Usage

Register checks, mount the handlers, and mark the checker ready once
startup has finished and stopping when shutdown begins:

```go
checker := health.New(health.WithLogger(log))
checker.MustAdd(
    health.Check{Name: "db", Required: true, Func: db.PingContext},
    health.DirWritable("data.writable", cfg.DataDir),
    health.DiskSpace("data.disk", cfg.DataDir, 1<<30, 5), // keep 1 GiB and 5% free
)

mux.Handle("GET /healthz", checker.Liveness())
mux.Handle("GET /readyz", checker.Readiness())
admin.Handle("GET /health", checker.Details()) // behind authentication

go checker.Run(ctx, 15*time.Second) // keeps Snapshot fresh for metrics
checker.MarkReady()

<-ctx.Done()
checker.MarkStopping() // readiness answers 503 while connections drain
_ = server.Shutdown(shutdownCtx)
```

The healthcheck subcommand:

```go
if err := health.Probe(ctx, "http://127.0.0.1:8080/readyz"); err != nil {
    fmt.Fprintln(os.Stderr, err)
    os.Exit(1)
}
```

A readiness answer (details only from `Details` or `WithDetails`):

```json
{"status":"degraded","checks":[
  {"name":"db","status":"ok","required":true,"duration_ms":0.42},
  {"name":"data.disk","status":"degraded","required":false,"code":"disk_low"}
],"checked_at":"2026-01-02T03:04:05Z"}
```

## Behavior

- **States**: `starting` until `MarkReady`, then `ready`,
  `degraded` (an optional check or a `Degrade` error failed) or
  `failed` (a required check failed), and `stopping` after
  `MarkStopping`. Readiness answers 200 when ready, 200 when degraded
  (`WithDegradedStatus(503)` changes it) and 503 otherwise. Liveness
  always answers 200 and runs no checks.
- **Checks** run concurrently, each bounded by its `Timeout` (default
  2s). A check that ignores its context is abandoned at the timeout and
  not started again until it returns. Panics are recovered and reported
  with code `panic`.
- **Flag and custom codes**: `Flag(name, code, ok)` is a check that
  fails with `code` while `ok()` is false; `WithCode(CodeDiskLow, "disk_reserve")`
  makes `DiskSpace` and `DirWritable` report your own code.
- **Codes and details**: public responses carry short codes
  (`timeout`, `check_failed`, `disk_full`, your own from `Fail`
  and `Degrade`); error text, which may name paths and hosts, only
  appears in `Details`, in logs and with `WithDetails`.
- **Caching**: an evaluation is reused for 1s (`WithCacheTTL`) so an
  open endpoint cannot multiply load on dependencies. An evaluation whose
  request was canceled is not cached. `Snapshot` never runs checks.
- **Errors**: `Add` returns `ErrInvalidCheck` or
  `ErrDuplicateCheck`; `Probe` returns `ErrInvalidURL`,
  `ErrUnhealthy` (non-2xx, status only; body summary opt-in) or the transport
  error; `StatDisk` returns an `*os.PathError` or `ErrUnsupported`
  (platforms other than Linux and macOS).
- **Tests**: `WithClock` takes any clock with `Now` and `After`
  (the go-x `clock` module's fake clock fits), so caching, durations
  and `Run` are deterministic.
- **Concurrency**: a `Checker` is safe for concurrent use; the zero
  `Prober` is ready to use.

Guides: [readiness checks and shutdown](docs/readiness.md),
[healthcheck command](docs/probe.md) and
[disk and directory checks](docs/disk.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
