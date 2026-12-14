---
title: Remote sessions
weight: 70
summary: "Serve a store over HTTP with remote.NewHandler and an Authorizer, and run ordinary sessions on other hosts with remote.Client."
---

An agent on another host or in a container can run an ordinary `Session`
against a store it cannot reach directly. Package `remote` provides both
sides.

## Server

```go
auth := func(r *http.Request, scope memory.Scope, write bool) error {
    caller, ok := callers[r.Header.Get("Authorization")]
    if !ok {
        return apperr.ErrUnauthenticated // 401
    }
    if !caller.may(scope, write) {
        return errors.New("denied") // 403
    }
    return nil
}
mux.Handle("/memory/", http.StripPrefix("/memory", remote.NewHandler(store, auth)))
```

- An `Authorizer` is required: `NewHandler` panics without one. It sees each
  request, the scope and whether the call writes.
- Two endpoints, both `POST` with JSON bodies: `/checkout` (scope, revision,
  hashes the caller already has) returns a `memory.Tree`, and `/commit`
  (scope, base, changes, meta) returns a `memory.Result`.
- All [validation](limits.md) and [merging](merging.md) happen on the server.
- Request bodies are capped by `WithMaxBodyBytes` (default 96 MiB). Errors
  are RFC 9457 problem documents from the apperr module. 5xx responses are
  logged when `WithLogger` is set.

## Client

```go
client, err := remote.NewClient("https://memory.example/memory",
    remote.WithRequestEditor(func(r *http.Request) error {
        r.Header.Set("Authorization", "Bearer "+token)
        return nil
    }))
s, err := memory.OpenSession(ctx, client, memory.SessionSpec{ID: runID, Dir: dir, StateDir: state, Mounts: mounts})
```

`Client` implements `memory.Repository`, the interface sessions work
against. Error codes map back to the memory sentinels, so
`errors.Is(err, memory.ErrSecret)` works the same over the wire.
`Checkout` sends the hashes the session already has, so refreshes transfer
only new content.
