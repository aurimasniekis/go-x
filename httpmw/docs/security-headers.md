---
title: Security headers
weight: 30
summary: "The headers SecurityHeaders sets, writing a Content-Security-Policy with per-request nonces, and caching rules with NoStore."
---

`SecurityHeaders` sets these headers on every response before the handler
runs:

| Header | Value |
| ------ | ----- |
| `Content-Security-Policy` | `DefaultCSP(nonce)`, or your `SecurityConfig.CSP` |
| `X-Content-Type-Options` | `nosniff` |
| `X-Frame-Options` | `DENY` |
| `Referrer-Policy` | `no-referrer` |
| `Cross-Origin-Opener-Policy` | `same-origin` |
| `Cross-Origin-Resource-Policy` | `same-origin` |
| `Permissions-Policy` | `camera=(), microphone=(), geolocation=(), payment=(), usb=()` |
| `Strict-Transport-Security` | `max-age=63072000; includeSubDomains`, only with `HSTS: true` |

A handler can change or delete any of them before it writes its response,
for example to allow one page to be framed.

Turn on `HSTS` only when the site and every subdomain are served over
HTTPS: browsers remember it for two years.

## Content-Security-Policy and nonces

Every request gets a fresh nonce: 26 characters of base32, 128 bits from
`crypto/rand`. `DefaultCSP` allows scripts and styles from the page's own
origin and inline `<script>` and `<style>` elements that carry the nonce:

```text
default-src 'self'; script-src 'self' 'nonce-N'; style-src 'self' 'nonce-N';
img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none';
base-uri 'none'; form-action 'self'; frame-ancestors 'none'
```

Put the nonce into templates from the request context:

```go
data := struct{ Nonce string }{Nonce: httpmw.Nonce(r.Context())}
// <script nonce="{{.Nonce}}">boot()</script>
```

To allow more, build on the default or write your own policy. The function
gets the request, so policies can differ per path:

```go
httpmw.SecurityHeaders(httpmw.SecurityConfig{
    CSP: func(r *http.Request, nonce string) string {
        csp := httpmw.DefaultCSP(nonce)
        if strings.HasPrefix(r.URL.Path, "/player/") {
            csp = strings.Replace(csp, "img-src 'self' data:", "img-src 'self' data: https://images.example.com", 1)
        }
        return csp
    },
})
```

Return `""` to send no policy, for example for API paths that only serve
JSON.

Inline `style="..."` attributes are blocked by `DefaultCSP`; component
libraries that set them need `style-src-attr 'unsafe-inline'` added to
the policy.

## Caching

`NoStore` sets `Cache-Control: no-store` on responses whose path starts
with one of its prefixes, or on all responses when given none:

```go
httpmw.NoStore("/api/", "/login", "/logout", "/account")
```

Use it for anything personal: API responses, login and account pages. The
prefixes are plain string prefixes: `"/api/"` matches `/api/users` but not
`/api`. Handlers can still set their own `Cache-Control`.
