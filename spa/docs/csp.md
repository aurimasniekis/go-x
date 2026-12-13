---
title: Content Security Policy and nonces
weight: 30
summary: "Send a Content-Security-Policy with the shell, add a per-request nonce to its tags, share the nonce with middleware, and pass it to UI libraries through a meta tag."
---

A Content-Security-Policy tells the browser which scripts and styles it may
run. The handler sends one with the shell only; assets do not need it.

## A policy without a nonce

Bundled apps load their code from the same origin, so a strict policy works
without nonces:

```go
spa.WithCSP(spa.StrictCSP)
```

`StrictCSP` allows scripts, styles, fonts and requests only from the
origin, images from the origin and `data:` URLs, inline style attributes
(many component libraries set them), and forbids plugins, `<base>` and
framing. Pass your own string to change any of it. New rejects a policy with
control characters with `ErrInvalidOption`.

## Nonces

Some apps need inline scripts or style elements created at run time, for
example a CSS-in-JS library. A nonce allows exactly those that carry it.
`WithNonce` rewrites the shell on every request:

- every `<script`, `<style` and `<link` start tag gets `nonce="…"` right
  after its name;
- when a meta name is given, `<meta name="…" content="…">` becomes the
  first element of the head, or goes before the first such tag when the
  document has no `<head>` tag.

Comments (empty ones such as `<!-->` included) and the text inside the raw
text and escapable raw text elements `script`, `style`, `textarea`,
`title`, `xmp`, `iframe`, `noembed` and `noframes`, and everything after
`<plaintext>`, are left alone, so markup in an inline script is not touched.
An element ends at `</name` followed by whitespace, `/` or `>`. `noscript`
content is treated as markup, so a `<style>` inside it gets a nonce. The
document is scanned once by `New`; each request only joins the pieces.

Use `NonceCSP`, or your own policy with `NoncePlaceholder`, so the header
names the same nonce:

```go
spa.WithNonce(nil, "csp-nonce"),
spa.WithCSP(spa.NonceCSP), // 'nonce-{nonce}' becomes 'nonce-<value>'
```

With a nil function the handler makes a fresh nonce per request with
[`NewNonce`](../spa.go). New rejects a policy containing the placeholder
without `WithNonce`.

## Nonces from middleware

When middleware already sets the security headers, it owns the nonce. Keep
it in the request context and hand it to the handler, and leave `WithCSP`
out so the header is not sent twice:

```go
type nonceKey struct{}

func securityHeaders(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        nonce := spa.NewNonce()
        w.Header().Set("Content-Security-Policy",
            "script-src 'self' 'nonce-"+nonce+"'; object-src 'none'; base-uri 'none'")
        next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), nonceKey{}, nonce)))
    })
}

ui, err := spa.New(files, spa.WithNonce(func(r *http.Request) string {
    nonce, _ := r.Context().Value(nonceKey{}).(string)
    return nonce
}, "csp-nonce"))
```

A nonce must be 1 to 256 base64 or base64url characters, so it needs no
escaping in the header or the HTML. Any other value, an empty one included
(say, the middleware did not run), fails the request with 500 through the
error function instead of serving a shell the policy would block.

## The meta tag

Libraries that create `<style>` elements at run time need the nonce in
JavaScript. Read it from the meta tag:

```js
const nonce = document.querySelector('meta[name="csp-nonce"]')?.content;
```

and pass it to the library's nonce setting. The meta tag exposes the nonce to
every script on the page, which is the usual trade-off for such libraries;
leave the meta name out when nothing needs it. The meta name must contain only
letters, digits, `-`, `_`, `.` and `:`.

## Caching

A shell with a nonce is sent with `no-store` and without an ETag: a cached
copy would carry an old nonce that no longer matches the header. See
[Caching](caching.md).
