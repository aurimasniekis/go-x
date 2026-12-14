# mcpclient

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/mcpclient.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/mcpclient)

Pooled MCP client gateway: sessions per owner and server with shared connects, idle close and concurrency limits, capped tool lists and results, namespaced tools, sanitized errors and SSRF-safe streamable HTTP.

It sits between an agent runtime and the MCP servers the agent may use:
one pooled session per owner and server, bounded in time, count, concurrency
and size, and errors that are safe to show to a model. It does not decide who
may use what; keep grants and approvals in your application.

## Install

```sh
go get github.com/aurimasniekis/go-x/mcpclient@latest
```

## Usage

```go
policy, _, _ := netpolicy.TrustedEndpoint("http://localhost:8080") // or the zero Policy for public https
pool, err := mcpclient.NewPool(func(ctx context.Context, s mcpclient.Server) (mcp.Transport, error) {
    return mcpclient.HTTPTransport(s.URL, s.Headers, &policy)
}, mcpclient.WithIdleTimeout(5*time.Minute), mcpclient.WithPerServer(4))
if err != nil {
    return err
}
defer pool.Close()

srv := mcpclient.Server{ID: "srv_1", Slug: "files", URL: "http://localhost:8080/mcp",
    Headers: map[string]string{"Authorization": "Bearer " + token}}
tools, err := pool.Tools(ctx, runID, srv)       // names: tool.QualifiedName() == "files__read"
res, err := pool.Call(ctx, runID, srv, "read", []byte(`{"path":"a.txt"}`))
fmt.Println(res.Text())
```

Serve only some tools of a server to a sandboxed agent, without its credentials:

```go
served, err := pool.Serve(ctx, runID, srv, []string{"read"}) // *mcp.Server with just "read"
```

Route a model's tool call back with `mcpclient.SplitName("files__read")`.
Failures are `*mcpclient.Error` values: `errors.Is(err, mcpclient.ErrBusy)`,
`ErrTooLarge`, `ErrDenied`, `ErrTimeout`, `ErrUnavailable`, `ErrRejected`.

## Guides

- [Sessions and limits](docs/sessions.md): keys, shared connects, idle close,
  revisions, slots and caps.
- [Reaching servers safely](docs/transport.md): egress policy, headers,
  body caps, errors and what never leaves the pool.
- [Serving a subset of a server](docs/serve.md): an allowlisted in-process
  `mcp.Server` for sandboxed agents.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
