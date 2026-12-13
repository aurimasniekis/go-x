---
title: Failure behavior and security
weight: 20
summary: "What each command does when the server is missing, slow or refuses the token, and how the token and the input are protected."
---

A relay that can hang or break Claude is worse than no relay, so every
command fails safe.

| Situation | `RunHook` | `RunStatusLine` | `RelayMCP` |
| --------- | ---------- | ---------------- | ------------ |
| No registration in the environment | `ErrNoEnv` | `ErrNoEnv` | `ErrNoEnv` |
| Server unreachable or slow | error, nothing printed | error; wrapped output still printed | error |
| Bad or revoked token | `ErrUnauthorized` | `ErrUnauthorized` | `ErrUnauthorized` |
| Callback fails or panics | `ErrServer` | line left empty | JSON-RPC error reply |

A **PermissionRequest** fails closed: `RunHook` prints
`DenyPermission(...)` and returns nil whenever the relay cannot answer,
for any of the reasons above, including a canceled context. The generated
hook command adds a static deny (`cmd || printf '<deny json>'`), so a
missing or crashing binary denies too.

For every other event, `RunHook` prints nothing and returns the error.
Log it and exit 0 (or any code other than 2): Claude Code treats those
as a non-blocking failure and carries on.

Bound the wait with the context you pass in; `Env.DialTimeout` (default
5 seconds) bounds connecting.

## Token and input

- The token is 256 random bits per session, compared in constant time.
  `Unregister` revokes it and closes the session's open connections:
  running hook functions see their ctx end and MCP relays stop. Treat
  `Registration.Token` as a secret: deliver it through Claude's
  environment, not a settings file, an MCP config or argv.
- Before the token is checked a connection has `Server.ReadTimeout`
  (default 10 seconds) to send a header of at most 4 KiB, and at most
  `Server.MaxPending` (default 64) such connections exist at once; extras
  are closed. The payload of a hook or status call (up to 16 MiB; hook input
  from the command is capped at 8 MiB) is only read after authentication.
- A hook function's ctx ends when the command goes away (Claude killed it
  at its timeout, or the process exited), when `Server.HookTimeout` /
  `PermissionTimeout` passes, or when the session is unregistered. The
  MCP connection's ctx ends as soon as the relay disconnects, before the
  server waits for in-flight calls.
- MCP messages are handled in arrival order: notifications and
  `initialize` run inline, so a pipelined `initialize`, `initialized`,
  `tools/list` works; other requests run concurrently, at most 32 per
  connection.
- Status line and StopFailure input reaches your code only through
  `SanitizeStatus` and `SanitizeStopFailure`: an allowlist of fields,
  strings cut to 512 bytes and stripped of control characters, numbers
  clamped. Transcript paths and prompts are not carried over.
- Put the socket in a directory only the session's user can enter; the
  token is the second line of defense, not the first.

## Threat model

The token lives in Claude's environment, so every process Claude starts
can read it, including the commands the model runs through its Bash tool.
Such a process can:

- call the relayed MCP tools directly, without Claude's permission
  prompts;
- send hook or status events (Stop, PostToolUse, StopFailure, ...) for its
  own session.

The token keeps sessions and users apart; it does not keep a session apart
from its own tools. Do not treat a hook payload as proof that something
happened, and do not expose through `OnMCP` anything the session must not
be able to do unprompted. Hook functions always see the session the token
belongs to, never one named in the payload.

When the command cannot read or parse its input at all, `RunHook` returns
an error before it knows the event, so it cannot print a deny. Make the
command exit non-zero in that case (not 2) for permission hooks; the
static fallback in the generated command then denies.
