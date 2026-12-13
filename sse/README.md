# sse

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/sse.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/sse)

Server-Sent Events for net/http: framed events with ids, comments, heartbeats, Last-Event-ID resume parsing and an authorization guard. Standard library plus the `clock` module.

## Install

```sh
go get github.com/aurimasniekis/go-x/sse@latest
```

## Usage

```go
func handler(rw http.ResponseWriter, r *http.Request) {
    w, err := sse.NewWriter(rw) // sets headers (incl. X-Accel-Buffering: no) and flushes
    if err != nil {            // sse.ErrNoFlush: the writer cannot stream
        http.Error(rw, err.Error(), http.StatusInternalServerError)
        return
    }
    after := sse.LastEventID(r) // resume point of a reconnecting client

    ctx, cancel := context.WithCancel(r.Context())
    defer cancel()
    go w.Heartbeat(ctx, 15*time.Second)

    _ = after
    _ = w.Event("change", "42", map[string]string{"k": "v"}) // string/[]byte verbatim, else JSON
}
```

## Guides

- [Streaming and guarding](docs/streaming.md): heartbeats, resuming after a reconnect and ending a stream when authorization is lost.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
