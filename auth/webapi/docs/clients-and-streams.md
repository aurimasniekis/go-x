---
title: API clients and event streams
weight: 15
summary: One route for pages and token clients, streams that end with the sign-in, audit attribution and the OpenAPI document.
---

## One route for pages and API clients

`api.Authenticate()` takes the path that fits the request:

| Request | Path |
| ------- | ---- |
| `Authorization: Bearer …` | The token only. A bad or empty token is 401, the cookie is not read, and no origin or CSRF check applies. |
| Anything else | The session cookie, as `api.Browser()`: same-origin and CSRF checks on unsafe requests. |

```go
mux.Handle("GET /v1/notes", api.Authenticate()(api.RequirePermission(readNotes)(notes)))
```

`Browser()` and `Bearer()` stay for routes that serve only one of the two.
Use one chain per route, and none around `api.Handler()`.
`RequireRecent` refuses token principals.

## Who did it

All three chains put the request on the context for [audit](../../../audit/README.md):
`audit.WithMeta` and, for a signed-in caller, `audit.WithActor`:

| Field | Session | API token |
| ----- | ------- | --------- |
| `Kind`, `ID`, `Name` | `user`, user ID, username | the token's owner |
| `Via` | `session` | `token` |
| `Run` | session ID | token record ID, never the token |

So an event the service records with the request's context needs no actor of
its own. A session still waiting for its second factor sets no actor.

### Request metadata

Middleware of your own may set `audit.WithMeta` before these chains, for
example a request ID, or `Via: "mcp"` for requests that arrive through MCP.
The chains keep every field that is already set and fill only the empty ones.
The events the API records itself (sign-ins, token changes and so on) carry
the same metadata.

| Field | Set earlier | Otherwise |
| ----- | ----------- | --------- |
| `RequestID`, `CorrelationID` | kept | left empty |
| `Via` | kept | `http` |
| `UserAgent` | kept | the `User-Agent` header |
| `IP` | kept | `WithClientIP` (default: `RemoteAddr`) |

A request cannot put values on its own context, so only your code decides
what counts as set earlier. Do not copy into it anything the client controls,
such as an untrusted `X-Forwarded-For`. An earlier `IP` changes the audit
record only: throttling, sessions and token checks always use
`WithClientIP`, so configure that one to resolve the address behind a proxy.

### Upgrading from v0.4.0

The v0.4.0 chains replaced `IP`, `UserAgent` and `Via` that were already on
the context, and so did the events the API records itself (also in earlier
versions). Now those values stay. No code change is needed. Check any
middleware that sets them before the API: its values now reach the audit log.

## Streams that end with the sign-in

A server-sent event stream or other long response is authenticated once, when
it opens. `EndWithSession` cancels the request's context when that stops
being true, with `context.Cause` equal to `webapi.ErrSessionEnded`. The
handler returns when its context ends, which SSE libraries do by themselves.

```go
revs := session.NewRevocations()
sessions, err := session.NewManager(store, session.WithRevocations(revs))
// ...
mux.Handle("GET /events", api.Authenticate()(api.RequireAuth(
    api.EndWithSession()(events))))
```

| Cause | Ends the stream |
| ----- | --------------- |
| Sign-out or revocation of the session | at once with `session.WithRevocations`, else within the interval |
| Expiry, idle timeout, `session.WithCheck` refusing | within the interval |
| User removed or disabled (`UserByID` returns `ErrNotFound`) | within the interval, or at once when their sessions are revoked too |
| Token revoked or expired | within the interval: tokens send no signal |
| A store cannot be read | within the interval: the check fails closed |

The interval is 30 seconds (`WithRecheck`). Signals reach only the process
that revoked; other processes notice at their next check.

- Checks record no use, so a stream does not keep a session alive. A page
  whose only traffic is a stream reaches the idle timeout.
- A rotated session (reauthentication, password change, 2FA) closes the
  stream. The browser reconnects with the new cookie.
- Permissions are not checked again, and neither is the owner check of the
  token manager (`token.WithOwnerCheck`): make `UserByID` refuse disabled
  users.
- A handler blocked in a write does not see the context: keep write deadlines.

## OpenAPI

`api.OpenAPI()` returns an OpenAPI 3.1 document of exactly the endpoints this
configuration mounts, generated from the same table as the handler. Operation
IDs start with `auth` and schema names with `Auth`, it declares the session
cookie and the `X-CSRF-Token` header, and it has no `x-mcp` extensions, so
MCP tool generators leave these routes alone. The request and response types
are exported (`webapi.LoginRequest`, …) for Go clients and tests.

Operations and fields carry descriptions where a name or summary leaves out
something a caller must know. Where they depend on the configuration, they
state it: the token lifetimes of `WithTokenTTL`, in seconds, and the
`sso_flow` parameter only with `WithSSOFlowParam`.

The token and linking operations list 404 `not_found`, also on an instance
that mounts them. One document can so describe several instances: one without
API tokens or identity linking answers those endpoints with that problem.

The API mounts no URL for it: serve it yourself, apart from the service's own
document.

```go
doc, err := api.OpenAPI()
// ...
mux.HandleFunc("GET /auth-openapi.json", func(w http.ResponseWriter, _ *http.Request) {
    w.Header().Set("Content-Type", "application/json")
    _, _ = w.Write(doc)
})
```
