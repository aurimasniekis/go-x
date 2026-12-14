---
title: Serving a subset of a server
weight: 30
summary: Re-serve an allowlisted part of an upstream server as an in-process mcp.Server, so a sandboxed agent gets some tools and no credentials.
---

A sandboxed agent (for example a headless Claude Code in a container)
should reach a remote MCP server without holding its credentials and with
only some of its tools. [`Pool.Serve`](../serve.go) does that:

```go
upstream := mcpclient.Server{ID: "srv_1", Slug: "files", URL: url,
    Headers: map[string]string{"Authorization": "Bearer " + token}}
served, err := pool.Serve(ctx, runID, upstream, []string{"read_file", "list_dir"})
// hand served to the agent's session, for example through an MCP bridge
```

The headers stay in `upstream`, on the pool's side: the served server never
sees them and the agent never receives them.

## What the agent sees

- Only the allowed tools are listed and callable, under their own names
  (not namespaced). Any other tool does not exist for the agent, so a
  read-only allowlist stays read-only even when the upstream token could
  write.
- Name, title, description, input schema and the read-only hint are copied
  from the upstream when `Serve` runs. The list is fixed from then on;
  call `Serve` again to pick up upstream changes.

## Calls

Each call is forwarded through `Pool.Call`, so the limits of
[sessions and limits](sessions.md) apply: concurrency slots, call timeout,
argument and result caps, and a transparent reconnect after an idle close.
A failed call reaches the agent as a tool result with `isError` set and the
sanitized error text (see [reaching servers safely](transport.md)), never
addresses, URLs or header values. Results of the upstream are passed on
unchanged.

## Construction errors

`Serve` fails with `ErrInvalidOption` for an empty allowlist or an empty
name, with `ErrUnknownTool` (naming the missing tools) when the upstream
does not offer an allowed tool, and with the errors of `Pool.Tools`
otherwise.
