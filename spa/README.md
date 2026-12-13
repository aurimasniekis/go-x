# spa

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/spa.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/spa)

Serve a built single-page web UI, usually embedded in the binary, with the
rules such a UI needs: client-side routes get `index.html`, hashed assets
are cached as immutable, a missing asset is a 404 instead of the shell, dot
files are never served, an API prefix never gets the UI, and the shell can
carry a per-request CSP nonce. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/spa@latest
```

## Usage

Embed the bundler's output directory and mount the handler at the root,
next to the API:

```go
//go:embed all:dist
var dist embed.FS

ui, err := spa.New(spa.Sub(dist, "dist"),
    spa.WithAPIPrefix("/api"),
    spa.WithRevalidate("sw.js", "manifest.webmanifest"),
    spa.WithETag(),
    spa.WithCSP(spa.StrictCSP),
)
if err != nil {
    return err
}

mux := http.NewServeMux()
mux.Handle("/api/", api)
mux.Handle("/", ui)
```

With a nonce, every script, style and link tag of the shell gets a fresh
`nonce` attribute on each request, and the policy names it:

```go
ui, err := spa.New(spa.Sub(dist, "dist"),
    spa.WithNonce(nil, "csp-nonce"),  // nil: a new nonce per request
    spa.WithCSP(spa.NonceCSP),        // {nonce} is replaced by it
)
```

## Behavior

| Request | Response |
| ------- | -------- |
| an existing file under `assets/` | the file, `public, max-age=31536000, immutable` |
| `/`, the shell file (`/index.html`, or the `WithShell` file) or a path without an extension | the shell, `no-cache` (`no-store` with a nonce) |
| a file named by `WithRevalidate` | the file, `no-cache` |
| any other existing file | the file, `public, max-age=3600` |
| a missing path with an extension, or anything missing under `assets/` | 404 |
| a path with a segment starting with `.` | 404 |
| a file or directory named by `WithHidden` | 404, also for a direct request |
| an API prefix or a path under it, any method | 404 |
| a method other than GET or HEAD | 405 with `Allow: GET, HEAD` |
| a route when the tree has no shell | 503, or the `WithNotBuilt` handler |

Every successful response has `X-Content-Type-Options: nosniff`. The tree
is read into memory once by `New`. `WithErrorHandler` writes errors in the
application's own format. A `Handler` is safe for concurrent use.

## Guides

- [Embedding and mounting](docs/embedding.md): go:embed, `Sub`, the API
  prefix, a UI that is not built, error envelopes and development servers.
- [Caching](docs/caching.md): what each file gets, service workers, ETags and
  deploys.
- [Content Security Policy and nonces](docs/csp.md): `StrictCSP`, nonces from
  middleware or the handler, the meta tag and what is rewritten.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
