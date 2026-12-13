---
title: Timeouts and limits
weight: 10
summary: "What each server timeout and the header limit protect against, the defaults New applies, and how to override or turn one off."
---

An `http.Server` built as a struct literal has no timeouts at all: a client
can open a connection and send one header byte a minute, or read the
response one byte at a time, and hold a goroutine and a file descriptor for
as long as it likes. [`New`](../server.go) sets every limit.

## The limits

| Field | Default | Bounds | Protects against |
| ----- | ------- | ------ | ---------------- |
| `ReadHeaderTimeout` | 10s | reading the request line and headers | slow-header clients (Slowloris) |
| `ReadTimeout` | 30s | reading the whole request, body included | slow uploads holding a handler |
| `WriteTimeout` | 60s | from the end of the headers to the end of the response | clients that stop reading |
| `IdleTimeout` | 120s | waiting for the next request on a keep-alive connection | idle connections piling up |
| `MaxHeaderBytes` | 64 KiB | request line plus headers | memory spent on huge headers |

The write timeout matters as much as the read ones: a server without it
lets a client that never reads keep a handler blocked in `Write` forever.
Leave it on server-wide and lift it per request where a response is meant
to last (see [streaming](streaming.md)).

## Overriding

Every `Config` field follows one rule:

- **zero**: the default from the table (the `Default*` constants);
- **negative**: no limit (`MaxHeaderBytes`: net/http's 1 MiB);
- **positive**: used as given.

```go
srv := httpserver.New(h, httpserver.Config{
    Addr:         ":8080",
    ReadTimeout:  5 * time.Minute, // large uploads
    WriteTimeout: -1,              // no write deadline; prefer a per-request one
})
```

`Config` is plain data, so an application can embed it in its own
configuration type and load it from a file. The returned `*http.Server` can
still be adjusted before it serves, for settings `Config` does not cover
(`ConnState`, `Protocols`, `HTTP2`).

## Per-request deadlines

`http.ResponseController` changes the deadlines of one request without
touching the server:

```go
func upload(w http.ResponseWriter, r *http.Request) {
    rc := http.NewResponseController(w)
    _ = rc.SetReadDeadline(time.Now().Add(10 * time.Minute))
    // read r.Body ...
}
```

## TLS and the handler

`Config.TLS` is cloned, so later changes to the caller's config do not
reach the server, and its `MinVersion` is raised to TLS 1.2 when unset. A
nil handler serves 404 rather than `http.DefaultServeMux`, where packages
such as `net/http/pprof` register debug endpoints as a side effect of
being imported.
