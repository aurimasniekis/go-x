---
title: Caching
weight: 20
summary: "The Cache-Control each kind of file gets, why, how to handle service workers and manifests, what ETags add, and what happens across deploys."
---

A single-page app is a small HTML shell that loads large, content-hashed
bundles. The shell must always be fresh, and the bundles can be cached
forever because a new build gives them new names. [`New`](../spa.go) applies
these rules:

| File | Cache-Control | Why |
| ---- | ------------- | --- |
| the shell (`index.html`, every route) | `no-cache` | always revalidated, so a deploy is seen on the next load |
| the shell with a nonce | `no-store` | its body differs on every request |
| under an immutable prefix (`assets/`) | `public, max-age=31536000, immutable` | names change with content |
| named by `WithRevalidate` | `no-cache` | stable names whose content changes |
| any other file | `public, max-age=3600` | stable names, such as `favicon.svg` and `robots.txt` |

Error responses get no Cache-Control from the handler.

## Immutable prefixes

Only put files whose names change with their content under an immutable
prefix. The default, `assets/`, is where Vite writes hashed output. Other
bundlers use other directories:

```go
spa.WithImmutablePrefix("static/js", "static/css") // replaces assets/
spa.WithImmutablePrefix()                           // nothing immutable
```

A request under an immutable prefix that names no file is a 404 even without
an extension, because no client-side route lives there. A plain file whose
name matches the directory alone, such as a file called `assets`, is an
ordinary file with the default cache rule.

## Service workers and manifests

A service worker (`sw.js`) and a web app manifest keep their names across
builds. Name them with `WithRevalidate`, so that browsers check for a new
version on every load:

```go
spa.WithRevalidate("sw.js", "manifest.webmanifest")
```

A `.webmanifest` file is served as `application/manifest+json` whatever the
system MIME table says, because browsers need that type to install a PWA.

`WithRevalidate` wins over the immutable prefixes, so it also works for a
stable name inside `assets/`.

## ETags

`WithETag` computes a strong ETag for every file at start-up (the first 128
bits of its SHA-256, in hex) and answers a matching `If-None-Match` with
`304 Not Modified`. Revalidation of the shell and of `no-cache` files then
costs a header round trip instead of the body. Builds of the same content
give the same ETags, so restarts and replicas agree.

The shell with a nonce gets no ETag: it changes on every request, so there
is nothing to revalidate.

Without `WithETag` there is no validator (embedded files have no
modification time), so `no-cache` responses are downloaded again each time.
Turn it on unless start-up hashing of a very large tree matters.

## Across a deploy

A browser that loaded the previous shell may still ask for the previous
hashed bundles, for example when it lazily loads a route chunk. The new
binary no longer has them and answers 404. Handle this in the frontend: on a
failed dynamic import, reload the page to fetch the new shell. Vite fires a
`vite:preloadError` event for this case.

## Compression

The handler does not compress. Put compression in middleware or a reverse
proxy in front of it; the `ETag` of a compressed response then belongs to
that layer.
