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

- The token is 256 random bits per session, compared in constant time, and
  revoked by `Unregister`. Treat `Registration.Token` as a secret: deliver
  it through the child's environment, not a settings file or argv.
- Protocol lines are capped at 16 MiB and hook input at 8 MiB.
- Status line and StopFailure input reaches your code only through
  `SanitizeStatus` and `SanitizeStopFailure`: an allowlist of fields,
  strings cut to 512 bytes and stripped of control characters, numbers
  clamped. Transcript paths and prompts are not carried over.
- Put the socket in a directory only the session's user can enter; the
  token is the second line of defense, not the first.
