---
title: Healthcheck command
weight: 20
summary: Add a healthcheck subcommand that probes the readiness endpoint, for container images without a shell or curl.
---

Minimal images (distroless, scratch) have no shell and no curl, so a
container `HEALTHCHECK` has to run the service binary itself. `Probe`
is the body of that subcommand: it sends one GET and returns nil for any
2xx answer.

## The subcommand

```go
func healthcheck(ctx context.Context, args []string) int {
    fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
    url := fs.String("url", "http://127.0.0.1:9090/readyz", "health endpoint")
    timeout := fs.Duration("timeout", 3*time.Second, "request timeout")
    if err := fs.Parse(args); err != nil {
        return 2
    }
    p := health.Prober{Timeout: *timeout}
    if err := p.Probe(ctx, *url); err != nil {
        fmt.Fprintln(os.Stderr, err)
        return 1
    }
    return 0
}
```

```dockerfile
HEALTHCHECK --interval=30s --timeout=5s CMD ["/app/server", "healthcheck"]
```

Probe the address the service listens on inside the container, usually a
loopback management port.

## What counts as healthy

- Any 2xx answer is healthy; everything else returns an error wrapping
  `ErrUnhealthy`, such as
  `health: unhealthy: http://127.0.0.1:9090/readyz answered 503 Service Unavailable`.
  The response body is not included, because a failing service may put
  secrets in it. Set `Prober.IncludeBody` to append a short summary, such
  as `(status stopping)`: the `status` of a JSON report, or the start of
  a text body, cleaned to one printable line of at most 120 runes.
- No answer (connection refused, timeout) returns the transport error,
  wrapped with the URL.
- A URL that is not absolute `http` or `https` returns
  `ErrInvalidURL` without sending anything.
- Passwords in the URL are replaced with `xxxxx` in every message.

## The default client

The zero `Prober` uses its own client that ignores `HTTP_PROXY`,
opens a fresh connection and does **not** follow redirects: a 3xx is
unhealthy, so a redirect to a login page cannot pass for health. Set
`Prober.Client` for TLS settings or a custom transport; that client's
redirect and proxy settings then apply.

`Prober.Timeout` bounds the whole probe: zero uses 5s, a negative value
leaves it to the context.

## Readiness or liveness?

Probe readiness when the container runtime only reports the result (Docker
marks the container unhealthy). Probe liveness when a failed healthcheck
restarts the container, so a database outage does not restart every
instance; see [readiness checks and shutdown](readiness.md).
