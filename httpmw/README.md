# httpmw

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/httpmw.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/httpmw)

The standard middleware chain for `net/http` servers: request IDs, the
client address behind trusted proxies (including Cloudflare), panic
recovery, security headers with a per-request CSP nonce, `no-store` for
API paths, request body limits, slow-client progress guards and structured access
logs. Every
middleware is a plain `func(http.Handler) http.Handler`. Standard library
and go-x `ulid` only.

## Install

```sh
go get github.com/aurimasniekis/go-x/httpmw@latest
```

## Usage

```go
proxies, err := httpmw.ParsePrefixes(strings.Split(os.Getenv("TRUSTED_PROXIES"), ",")...)
if err != nil {
    return err
}

mux := http.NewServeMux()
mux.HandleFunc("GET /api/items/{id}", getItem)

handler := httpmw.Chain(
    httpmw.RequestID(httpmw.RequestIDConfig{}),             // X-Request-ID, a ULID
    httpmw.Resolver{Trusted: proxies}.Middleware,           // client IP
    httpmw.SecurityHeaders(httpmw.SecurityConfig{HSTS: true}),
    httpmw.NoStore("/api/", "/account"),
    httpmw.AccessLog(httpmw.AccessLogConfig{Logger: logger}),
    httpmw.Recover(logger, nil),                            // panic -> 500 problem+json
    httpmw.LimitBody(1<<20, nil),                           // 1 MiB bodies
)(mux)
```

In handlers:

```go
id := httpmw.RequestIDFrom(r.Context())   // "01JGZB8K7Q..."
ip := httpmw.ClientIPFrom(r.Context())    // netip.Addr
nonce := httpmw.Nonce(r.Context())        // for <script nonce="...">
```

## Behavior

- **Client IP**: `X-Forwarded-For` is believed only when the TCP peer is in
  `Resolver.Trusted`; the walk goes right to left over every header line
  and stops at the first untrusted hop, so addresses a client puts in the
  header are ignored. `Resolver.Cloudflare` lists edge networks whose
  `CF-Connecting-IP` is believed. See [client addresses](docs/client-ip.md).
- **Request IDs**: incoming `X-Request-ID` values are ignored unless
  `TrustIncoming` is set, and even then only short, log-safe values are
  kept.
- **Body limits**: `LimitBody` caps every request body. `LimitBodyFunc`
  chooses the cap per request, so one route (an upload) can have a larger
  one inside a global chain:

  ```go
  httpmw.LimitBodyFunc(1<<20, func(r *http.Request) int64 {
      if r.URL.Path == "/api/import" {
          return 90 << 20
      }
      return 0 // the default, 1 MiB
  }, nil)
  ```

  See [the middleware stack](docs/stack.md).
- **Errors**: `Recover` and `LimitBody` answer with an RFC 9457 problem
  document by default; pass an `ErrorFunc` to use your own envelope. Panic
  values and stacks go to the log only.
- **Security headers**: a strict default CSP with a fresh 128-bit nonce per
  request, plus `nosniff`, `X-Frame-Options: DENY`, `no-referrer`,
  cross-origin and permissions policies; HSTS on request. See
  [security headers](docs/security-headers.md).
- **Slow clients**: `WriteProgress` puts an idle deadline on every write of
  up to 32 KiB, so a client that stops reading is cut off while a slow one
  that keeps reading is not (it replaces the server's `WriteTimeout`, and
  hijacked connections are released; `WithWriteWebSocketPaths` exempts chosen
  routes).
  `ReadProgress` does the same for request body reads, honours read
  deadlines the handler sets itself and marks a response `Connection:
  close` when the handler left the body unread. Idle times, chunk size
  and clock are options. See [slow clients](docs/slow-clients.md).
- **Access log**: one `http request` record per request (also when the
  handler panics) with method, path (never the query), `ServeMux` pattern,
  status, bytes, duration, request ID and client IP; a hook gets the same
  `Record` for metrics. See [the middleware stack](docs/stack.md) for the
  order that makes all of this work.

Related: same-origin checks and safe redirects are in
[auth/session](https://aurimasniekis.github.io/go-x/modules/auth/session/),
rate-limit keys in
[ratelimit](https://aurimasniekis.github.io/go-x/modules/ratelimit/).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
