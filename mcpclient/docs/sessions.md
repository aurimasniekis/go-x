---
title: Sessions and limits
weight: 10
summary: How the pool keys, shares, limits and closes sessions, and which option sets each limit.
---

A [`Pool`](../pool.go) keeps one MCP client session per `Key` (owner and
server ID). Upstream sessions may hold state (logins, cursors, open files),
so two owners never share one.

## Connecting

The first `Tools` or `Call` for a key dials; callers arriving meanwhile wait
for the same attempt. The attempt runs on its own context bounded by
`WithConnectTimeout`, so a caller that cancels leaves the connect running for
the others. A failed attempt is not remembered: the next call dials again.
The session lists the server's tools once, capped by `WithMaxTools`.

## Closing

| Cause | Detail |
| ----- | ------ |
| Idle | No call for `WithIdleTimeout` on the pool's clock (`WithClock`); a call in flight keeps it open |
| Failure | A call that fails without an answer from the server (transport error, timeout) drops the session; the next call reconnects. A JSON-RPC error the server sent (`ErrRejected`) keeps it |
| Revision | `Server.Revision` differs from the session's: reopened |
| Request | `CloseWhere` with a key matcher, `Close` for all |

Sessions close in the background after their callers return. `Close` waits
for them, is idempotent and, called on a nil pool, does nothing.

## Limits

- `WithMaxSessions`: open plus connecting sessions; more fail with
  `ErrTooManySessions`.
- `WithPerServer` or `Server.MaxConcurrent`: concurrent calls per server over
  all owners. A call waits for a slot until its context or the call timeout
  ends, then fails with `ErrBusy`.
- `WithCallTimeout` or `Server.CallTimeout`: covers slot wait, connect and
  the call.
- `WithMaxResult` or `Server.MaxResult`: the tool result's JSON; larger fails
  with `ErrTooLarge`. Arguments are limited to `MaxArgumentsBytes`.

A tool that ran and failed returns a `Result` with `IsError` set, not a Go
error, so the model can read it.

## Testing

Use `clock.Fake` with `WithClock` to test idle close without sleeping, and
`mcp.NewInMemoryTransports` in the dial function for an in-process server.
