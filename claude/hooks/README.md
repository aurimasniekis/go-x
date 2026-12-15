# claude/hooks

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/claude/hooks.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/hooks)

Hooks, status line and MCP relay for interactive Claude Code sessions: typed hook I/O and a token-authenticated socket between the supervising process and the commands Claude runs.

`claude -p` can call back into Go over the control protocol
([claude/headless](../headless)). An interactive session cannot: Claude
Code only runs commands. This module closes the gap. The command is your
own binary with a subcommand; it connects back to the supervising process
over a Unix socket, authenticates with a per-session token and relays the
call. Every path fails safe: a missing server never blocks Claude, and a
permission request fails closed to a deny.

## Install

```sh
go get github.com/aurimasniekis/go-x/claude/hooks@latest
```

## Usage

The supervising process:

```go
srv := &hooks.Server{Logger: logger}
srv.OnHook(hooks.HookPermissionRequest, func(ctx context.Context, session string, in hooks.HookInput) (hooks.HookOutput, error) {
    return hooks.AllowPermission(), nil
})
srv.OnStatusLine(func(ctx context.Context, session string, s hooks.StatusSnapshot) string {
    return fmt.Sprintf("%s %.0f%%", s.Model, s.ContextUsedPercent)
})
srv.OnMCP("tools", bridge) // anything with NewMCPSession, such as an mcpbridge bridge
// inside NewMCPSession/HandleMCP: hooks.SessionFromContext(ctx) is the registered session

l, _ := net.Listen("unix", socketPath)
go srv.Serve(ctx, l)

reg, _ := srv.Register("session-1")
env, _ := reg.Env()                                      // start the child with these variables
cfg, mcp, _ := reg.Settings("/usr/local/bin/app", "claude") // hooks, statusLine, mcpServers
```

The command side, in your binary's `main`, routed by the subcommand word
that `Settings` appended:

```go
env, err := hooks.EnvFromOS()
// args are what follows the binary and its fixed arguments:
// "hook", "statusline" or "mcp <name>".
switch args[0] {
case "hook":
    err = hooks.RunHook(ctx, env, os.Stdin, os.Stdout)
case "statusline":
    err = hooks.RunStatusLine(ctx, env, os.Stdin, os.Stdout, "")
case "mcp":
    err = hooks.RelayMCP(ctx, env, args[1], os.Stdin, os.Stdout)
}
```

The MCP relay (`RelayMCP`, `Server.OnMCP`) is harness-neutral: it works for
any stdio MCP client, such as Codex, not only Claude sessions. Only the
`CLAUDE_HOOKS_*` variable names and `Registration.Settings` output are
Claude-specific.

See the [guides](docs/) for the wiring, the failure behavior and the MCP
relay.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
