---
title: Running servers
weight: 20
summary: "Run a public and a management server as one Group: binding ports up front, the shutdown sequence, errors, request contexts and inherited listeners."
---

Services usually serve more than one listener: a public API and a private
management port for health checks and metrics. A [`Group`](../group.go)
runs them as one unit, so a failure in either stops both and one signal
shuts both down.

## A typical main

```go
func run(ctx context.Context, logger *slog.Logger) error {
    ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
    defer stop()

    g := &httpserver.Group{Logger: logger}
    g.Add("public", httpserver.New(publicHandler, httpserver.Config{Addr: ":8080"}))
    g.Add("management", httpserver.New(mgmtHandler, httpserver.Config{Addr: "127.0.0.1:9090"}))

    if err := g.Listen(ctx); err != nil {
        return err // a port is taken: nothing is serving yet
    }
    logger.Info("ready", "public", g.Addr("public"))
    return g.Run(ctx)
}
```

`Listen` is optional (`Run` binds whatever is not bound yet), but calling
it first reports a taken port before anything serves and lets the program
learn ports the system chose for `:0`, which is how tests run servers on
`127.0.0.1:0`.

The listeners stay open until `Run` returns. A group has no `Close`, so a
group whose `Listen` succeeded should be run; otherwise its ports stay bound
until nothing references the group anymore.

## The shutdown sequence

`Run` serves until its context ends or any server stops (it fails, or
some code calls its `Shutdown` or `Close`). Then:

1. The channel from `Draining(r.Context())` closes for every request and
   every `StreamContext` is canceled, so streams and long polls can finish
   (see [streaming](streaming.md)).
2. Connections that have not sent a whole request header are closed.
3. Every server's `Shutdown` runs at the same time: listeners close, idle
   connections close, and `Run` waits for in-flight requests.
4. If `ShutdownTimeout` (default 15s) runs out first, the remaining
   requests' contexts are canceled and their connections closed.

`Run` returns only after every server has stopped serving. Set
`ShutdownTimeout` a little below your supervisor's kill timeout (for
example 20s under a 30s `TimeoutStopSec` or
`terminationGracePeriodSeconds`); a negative value waits without limit.

## Connections without a request

Browsers open spare connections and may never use them.
`http.Server.Shutdown` alone waits for such a connection until it is about
5 seconds old, so a group closes it when shutdown starts.

This includes a connection partway through sending its first request header.
`net/http` does not serve a request whose header completes after `Shutdown`
begins, so no response is lost by closing it early. A `ConnState` hook set on
a server before `Run` keeps running.

## Request contexts

`Run` sets each server's `BaseContext`. A request's context:

- carries the values of the context passed to `Run` (a logger, a trace
  provider, anything stored with `context.WithValue`);
- is **not** canceled when that context ends, so a SIGTERM does not abort
  requests that could still finish;
- is canceled when the shutdown timeout runs out, when the client goes
  away, or when `Run` returns. For a context that ends when the drain
  starts, use `StreamContext`.

A `BaseContext` already set on the server is kept: `Run` composes with it
rather than replacing it. A request's context sees the values of the
server's own context first and then those of `Run`'s, and it is canceled
when either context ends, in the shutdown-timeout step, or when `Run`
returns.

## Errors

`Run` returns nil after a clean shutdown. Otherwise every failure is a
`*ServerError`, joined with `errors.Join`:

```go
err := g.Run(ctx)
if se, ok := errors.AsType[*httpserver.ServerError](err); ok {
    logger.Error("http", "server", se.Server, "op", se.Op, "err", se.Err)
}
if errors.Is(err, context.DeadlineExceeded) {
    // some requests were still running when the shutdown timeout ran out
}
```

| `Op` | When | `Err` |
| ---- | ---- | ----- |
| `listen` | binding the address failed; nothing was served and every listener is closed | the `net` error |
| `serve` | the server stopped on its own, for example a TLS config without a certificate | what `Serve` returned |
| `shutdown` | requests were still running at the deadline | `context.DeadlineExceeded` |

`ErrNoServers` (an empty group) and `ErrStarted` (`Listen` or `Run`
after `Run`) report misuse. `Add` panics on an empty or duplicate name,
a nil server, or after `Run`: those are programming errors.

## Inherited and custom listeners

`AddListener` serves on a listener the program already has, such as one
passed by the service manager (socket activation) or an in-memory listener
in tests. The server's `Addr` is ignored and the group closes the listener
when the server stops.

```go
f := os.NewFile(3, "public")             // first socket-activated descriptor
ln, err := net.FileListener(f)
if err != nil {
    return err
}
g.AddListener("public", httpserver.New(h, httpserver.Config{}), ln)
```

A server with a TLS config is served with TLS on any listener, and gets
HTTP/2 the way `net/http` enables it for TLS servers.
