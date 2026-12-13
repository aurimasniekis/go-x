---
title: Embedding and mounting
weight: 10
summary: "Embed the frontend build, mount the handler next to an API, handle a binary built without the frontend, return errors in your own format, and serve from disk during development."
---

A [`Handler`](../spa.go) serves one file tree. This guide shows how to get
the bundler's output into that tree and how to place the handler in a
server.

## Embed the build output

Bundlers such as Vite write the built UI into a directory, typically
`dist/` with an `index.html` and content-hashed files under `assets/`.
Embed the directory and narrow the tree to it with `Sub`:

```go
package web

import (
    "embed"

    "github.com/aurimasniekis/go-x/spa"
)

//go:embed all:dist
var dist embed.FS

// Handler serves the built UI.
func Handler() (*spa.Handler, error) {
    return spa.New(spa.Sub(dist, "dist"), spa.WithAPIPrefix("/api"))
}
```

The `all:` prefix also embeds dot files such as `dist/.gitkeep`, which keeps
the directory present in a fresh checkout so that `go build` works before
the frontend is built. The handler never serves dot files or anything inside
a dot directory, so a committed `.gitkeep` or a stray `.DS_Store` is never
visible. Files that must be public, such as `.well-known/security.txt`,
need their own route.

`Sub` panics only on an invalid directory name, which is a constant in your
code. A missing directory gives an empty tree.

## Mount next to the API

Register the API on its own patterns and the UI on `/`. The mux picks the
most specific pattern, so the UI only sees what the API does not handle:

```go
mux := http.NewServeMux()
mux.Handle("/api/", apiHandler)
mux.Handle("/", ui)
```

`WithAPIPrefix("/api")` still matters: if a route is missing from the API
mux, or the API mux is mounted with method patterns (`GET /api/users`) and
a request matches none of them, the request falls through to the UI. Without
the prefix a client would get the HTML shell with status 200 for an API
call. With it, any request for `/api` or below, with any method, is a 404.
Only whole segments match: `/apiary` is still a route.

To serve the UI under a path, strip the prefix first; the handler then sees
paths relative to the tree:

```go
mux.Handle("/app/", http.StripPrefix("/app", ui))
```

The bundler must be configured with the same base path (`base: "/app/"` in
Vite) so the shell links its assets correctly.

## Which paths get the shell

A path that names no file gets the shell when it looks like a client-side
route: it has no extension and is not under an immutable prefix. So
`/projects/42` and `/settings/` get the shell, while `/assets/app-old.js`
and `/logo.png` are a 404. A missing script answered with HTML would fail in
the browser with a confusing syntax or MIME error, and a cached copy would
keep failing; a 404 is clear.

Route segments with a dot, such as `/users/jane.doe`, therefore get a 404.
Design routes without dots, or encode them.

Only GET and HEAD are allowed; other methods get 405 with
`Allow: GET, HEAD`.

## A binary built without the frontend

When the tree has no `index.html`, routes get a 503 with a short message, or
the handler given to `WithNotBuilt`. Files that do exist are still served.
`Handler.Built` reports the state, for a startup log line or a health check:

```go
if !ui.Built() {
    logger.Warn("web UI is not built into this binary; only the API is available")
}
```

## A different shell, hidden files

The shell is `index.html` unless `WithShell` names another file. That is
for a tree with two entry pages, such as a Telegram Mini App shell next to
the main one, served by two handlers on the same tree. `WithHidden` makes
files (or directories) answer 404, also when requested directly, and keeps
them from ever being the fallback:

```go
main, err := spa.New(ui, spa.WithHidden("tg.html"))
tg, err := spa.New(ui, spa.WithShell("tg.html"), spa.WithHidden("index.html"))
```

With `WithShell`, a file called `index.html` is an ordinary file unless it is
hidden. New returns `ErrInvalidOption` when the shell itself is hidden.

## Errors in your format

By default errors are short plain-text bodies written by `http.Error`. Pass
`WithErrorHandler` to use the application's envelope, for example RFC 9457
problem details:

```go
spa.WithErrorHandler(func(w http.ResponseWriter, r *http.Request, status int) {
    w.Header().Set("Content-Type", "application/problem+json")
    w.WriteHeader(status)
    _ = json.NewEncoder(w).Encode(map[string]any{
        "type":   "about:blank",
        "title":  http.StatusText(status),
        "status": status,
    })
})
```

The function gets 404, 405 (with `Allow` already set), 500 (an invalid
nonce, see [Content Security Policy and nonces](csp.md)) and 503 (not built,
when `WithNotBuilt` is not set).

## Development

`New` reads the whole tree into memory once, so it suits embedded files and
fixed directories. During frontend development, run the bundler's own dev
server and proxy the API to the Go server, rather than rebuilding the Go
handler for every change. To serve a directory from disk instead, call
`spa.New(os.DirFS("web/dist"), ...)` again after each build.

Symlinks in a directory tree are served when they resolve to a regular file;
symlinks to directories and dangling symlinks are skipped. `os.DirFS` lets a
symlink point outside the root, and `New` reads its target, so prefer the
`FS` method of an `os.Root` (`root.FS()`) for trees on disk.
