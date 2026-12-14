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
auth := func(r *http.Request, scope memory.Scope, access remote.Access) error {
    caller, ok := callers[r.Header.Get("Authorization")]
    if !ok {
        return apperr.ErrUnauthenticated // 401
    }
    if !caller.may(scope, access) { // AccessRead, AccessWrite or AccessPolicy
        return errors.New("denied") // 403
    }
    return nil
}
stamp := remote.WithMeta(func(r *http.Request, scope memory.Scope, m *memory.Meta) error {
    m.Author = callers[r.Header.Get("Authorization")].name // trust the caller, not the body
    return nil
})
h, err := remote.NewHandler(store, auth, stamp)
if err != nil {
    return err
}
h = http.TimeoutHandler(h, 30*time.Second, "timeout") // and a concurrency limit
mux.Handle("/memory/", http.StripPrefix("/memory", h))
```

- An `Authorizer` is required: `NewHandler` returns `ErrInvalidOption`
  without one. It sees each request, the scope and the `Access` asked for:
  `AccessRead` for a checkout, `AccessWrite` for a commit, and
  additionally `AccessPolicy` for a commit with `Meta.Policy` set, which
  may change the collection's configuration below `.memory/`.
- The commit's `Meta` comes from the client. `Author`, `Session` and
  `Reason` are recorded in the history as sent unless `WithMeta` sets or
  checks them from the authenticated request; an error from it answers 403.
  When `WithMeta` turns `Meta.Policy` on, the `Authorizer` is asked for
  `AccessPolicy` too.
- Two endpoints, both `POST` with JSON bodies: `/checkout` (scope, revision,
  hashes the caller already has) returns a `memory.Tree`, and `/commit`
  (scope, base, changes, meta) returns a `memory.Result`.
- All [validation](limits.md) and [merging](merging.md) happen on the server.
- Request bodies are capped by `WithMaxBodyBytes` (default
  `DefaultMaxBodyBytes`, about 23 MiB: a commit of `DefaultCommitBytes`
  base64-encoded, plus room for metadata). Decoding a request holds its
  content a few times in memory, and a commit can take a while to merge, so
  wrap the handler in a timeout (`http.TimeoutHandler`) and a concurrency
  limit, and raise the body cap only together with `Limits.CommitBytes`.
- Errors are RFC 9457 problem documents from the apperr module, with one
  code per memory error (`forbidden_path`, `secret_in_content`,
  `too_large`, `invalid_scope`, `invalid_content`, `invalid_note`,
  `corrupt_object`, plus apperr's `not_found`, `conflict` (HTTP 409) for
  `ErrConflict` (stores built with `WithRejectStale`), `unavailable` for
  `ErrBusy` and `validation_failed` for `ErrInvalidOption`). A
  conflict problem carries the head revision (field `revision`) and each
  stale path with its current version (field = path), and the client turns
  it back into a `*memory.ConflictError`, so `errors.Is(err,
  memory.ErrConflict)` and `errors.As` work across the wire. 5xx responses
  are logged when `WithLogger` is set.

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
`errors.Is(err, memory.ErrSecret)` (and the others listed above) works the
same over the wire; authentication and authorization failures match
`apperr.ErrUnauthenticated` and `apperr.ErrForbidden`.
`Checkout` sends the hashes the session already has, so refreshes transfer
only new content. Responses are capped by `WithMaxResponseBytes` (default
`DefaultMaxResponseBytes`, enough for a whole collection of
`DefaultCollectionBytes`).

The client does not trust the server blindly:

- it never follows redirects (it copies the `http.Client` it is given and
  sets `CheckRedirect`), so credentials added by `WithRequestEditor` cannot
  reach another host and a `POST` is never turned into a `GET`; a redirect
  is an error;
- checkout content must hash to the blob it claims (`ErrCorrupt`
  otherwise), and a session refuses a tree whose paths are not clean,
  relative, non-hidden collection paths, so a server cannot make a session
  write outside its mount.
