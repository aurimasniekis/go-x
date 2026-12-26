# httpserver

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/httpserver.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/httpserver)

Safe `http.Server` defaults (every timeout set, a header size cap, no
accidental `DefaultServeMux`) and a `Group` that runs several servers
together and shuts them all down gracefully. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/httpserver@latest
```

## Usage

Build each server from a handler and a `Config`; zero fields take safe
defaults. Run the servers as one `Group` until a signal arrives:

```go
ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
defer stop()

g := &httpserver.Group{ShutdownTimeout: 20 * time.Second, Logger: logger}
g.Add("public", httpserver.New(api, httpserver.Config{Addr: ":8080"}))
g.Add("management", httpserver.New(metrics, httpserver.Config{Addr: "127.0.0.1:9090"}))

if err := g.Run(ctx); err != nil { // binds, serves, drains, shuts down
    logger.Error("http servers", "err", err)
    os.Exit(1)
}
```

## Behavior

- **Defaults**: header read 10s, request read 30s, response write 60s,
  keep-alive idle 120s, 64 KiB of request headers, graceful shutdown 15s.
  A zero `Config` field takes its default, a negative one turns that limit
  off. `Config.TLS` is cloned, with a TLS 1.2 minimum when unset.
- **No surprise handlers**: a nil handler serves 404, never
  `http.DefaultServeMux` (where `net/http/pprof` registers itself).
- **Group lifecycle**: `Listen` binds every address up front (a taken port
  fails before anything serves; `Addr` reports ports chosen for `:0`).
  `Run` serves until its context ends or any server stops, then shuts all
  servers down at once within `ShutdownTimeout`, then cancels the requests
  still running and closes their connections.
- **Silent connections**: when shutdown starts, connections that have not
  sent a whole request header (a browser's spare connection) are closed
  instead of holding it up. `net/http` would not serve them after that point
  anyway. Your `ConnState` hook still runs.
- **Request contexts**: `Run` sets every server's `BaseContext`. Requests
  keep the values of `Run`'s context but are not canceled when it ends, so
  in-flight requests finish during the drain. `Draining(r.Context())`
  closes when shutdown starts, for streams and long polls, and
  `StreamContext(r.Context())` is a context canceled then.
- **Errors**: failures are `*ServerError` values (server name, `listen`,
  `serve` or `shutdown`, cause) joined with `errors.Join`; a shutdown
  that ran out of time wraps `context.DeadlineExceeded`. `ErrNoServers`
  and `ErrStarted` report misuse.
- **Logging**: the group logs only to the `slog.Logger` you give it.
  `Config.Logger` routes `net/http`'s own error log (handler panics, TLS
  handshake failures) to slog; without one, `net/http`'s default stays.
- **TLS from files**: `NewCertReloader(certFile, keyFile)` serves a
  certificate and key and re-reads them when their modification time or
  size changes (checked on handshake; no goroutine) or on `Reload()`. A
  broken replacement keeps the last good certificate and is reported once
  to the logger and error callback. Put `r.TLSConfig()` in `Config.TLS`.
- **Concurrency**: the zero `Group` is ready to use, safe for concurrent
  use, and runs once.

Guides: [timeouts and limits](docs/timeouts.md),
[running servers](docs/running.md) and
[streaming and long-lived requests](docs/streaming.md) and
[TLS certificates from files](docs/tls.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
