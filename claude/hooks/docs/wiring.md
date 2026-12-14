---
title: Wiring a session
weight: 10
summary: "Run the server, register a session, hand Claude Code the generated settings and route the host binary's subcommands."
---

An interactive Claude Code session cannot call Go functions. It runs
commands, so the module turns each callback into a command that reaches
back to your process.

## 1. Start the server

```go
srv := &hooks.Server{Logger: logger} // zero value works; nil Logger is silent
srv.OnHook(hooks.HookPermissionRequest, decide)
srv.OnHook(hooks.HookStopFailure, func(ctx context.Context, session string, in hooks.HookInput) (hooks.HookOutput, error) {
    if f, ok := hooks.SanitizeStopFailure(in.Raw); ok {
        log.Printf("%s: %s", session, f.Error)
    }
    return hooks.HookOutput{}, nil
})
srv.OnStatusLine(render)

l, err := net.Listen("unix", socketPath) // directory mode 0700
go srv.Serve(ctx, l)
```

Register callbacks before the first session starts: `Registration.Settings`
emits an entry for every event that has a function at that moment. One
function serves an event for all sessions; it receives the session name.
`Serve` takes the address children dial from the listener unless you set
`Server.Network` and `Server.Address` (use that when children reach the
socket through a different path, as in a container).

## 2. Register the session

```go
reg, err := srv.Register("session-1") // ErrSession for an empty or duplicate name
defer srv.Unregister("session-1")     // revokes the token, closes its connections
env, err := reg.Env()                 // CLAUDE_HOOKS_ADDR, CLAUDE_HOOKS_TOKEN
cfg, mcp, err := reg.Settings("/usr/local/bin/app", "claude")
```

Start Claude with `env` in its environment: the hook and status line commands
and the MCP relay servers it launches all inherit it, so the token never
appears in a settings file, an `--mcp-config` file or argv. The generated
entries carry no `env` for that reason. Each hook gets a `timeout` equal to
the server's limit for the event (`Server.HookTimeout`, default 1 minute;
`Server.PermissionTimeout`, default 5 minutes) plus 5 seconds, so the
server answers (a permission with a deny) before Claude Code gives up on
the command and falls back to its own dialog. Render `cfg` and `mcp` with
[claude/settings](../../settings).

## 3. Route the subcommands

`Settings` runs `binary args...` followed by one of:

| Subcommand | Calls |
| ---------- | ----- |
| `hook` | `hooks.RunHook(ctx, env, os.Stdin, os.Stdout)` |
| `statusline` | `hooks.RunStatusLine(ctx, env, os.Stdin, os.Stdout, wrap)` |
| `mcp <name>` | `hooks.RelayMCP(ctx, env, name, os.Stdin, os.Stdout)` |

Read `env` with `hooks.EnvFromOS()`. Set `Env.Dial` to reach the server
through something other than the local network, such as a remote host's
socket.

## Status line wrapping

If the user already had a status line, pass its command as `wrap`. The
wrapped command's output is what Claude shows; the server still receives
the snapshot, and a dead server never hides the line.

## Hook input and output

`HookInput` decodes the common fields and keeps the whole input in `Raw`.
`HookOutput` carries `decision`, `reason`, `continue` and the
event-specific `hookSpecificOutput`. `DenyPermission` and
`AllowPermission` build the PermissionRequest answers. To also turn an
approval into a native rule, answer with `AllowPermissionWith(nil,
hooks.AllowRules(hooks.PermissionRule{ToolName: "Bash", RuleContent:
"go test:*"}))`: Claude Code then allows later matching requests in the
session itself. `updatedInput` and other `PermissionUpdate` types
(`setMode`, directories) are supported too.
