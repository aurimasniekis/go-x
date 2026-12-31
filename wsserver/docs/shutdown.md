---
title: Shutdown
weight: 50
summary: "What ends open sockets when a server drains, what Shutdown waits for, and the time budget."
---

Under `httpserver.Group`, open sockets end with `ErrDraining` as soon as the
group starts to shut down: what is queued is sent, then close code 1001. New
requests get 503.

`net/http` does not wait for hijacked connections, so the program must:

```go
err := group.Run(ctx)
stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
defer cancel()
err = errors.Join(err, ws.Shutdown(stop))
```

Without a group, call `Shutdown` yourself before or after `http.Server.Shutdown`;
it refuses new sockets and ends the open ones.

## Time budget

One connection closes within its close timeout, 5 seconds by default
(`WithCloseTimeout`); connections close in parallel. Give `Shutdown` more than
that. When its context ends first, it cuts the connections that are left and
returns the context's error.

A connection is finished only when its guard's check has returned. A check
that ignores its context makes `Shutdown` run to its deadline.
