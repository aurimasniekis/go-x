// Package hooks gives interactive Claude Code sessions what the control
// protocol gives claude -p: Go callbacks for hooks, the status line and
// in-process MCP servers.
//
// Claude Code runs a small command for each hook, for the status line and
// for each stdio MCP server. Here that command is the host application's
// own binary with a subcommand. It connects back to the supervising
// process over a Unix socket (or any [net.Conn] a [DialFunc] returns),
// proves itself with a per-session token, and relays the call. This
// package owns both ends.
//
// # Host side
//
// A [Server] holds the callbacks ([Server.OnHook], [Server.OnStatusLine],
// [Server.OnMCP]) and serves a [net.Listener] ([Server.Serve]).
// [Server.Register] admits a session and returns a [Registration]: its
// Env is the environment the child process needs, and its Settings is the
// Claude Code configuration (hooks, statusLine, mcpServers) that points
// back at the host's binary.
//
// # Command side
//
// The host's main routes the subcommands to [RunHook], [RunStatusLine]
// and [RelayMCP], after reading the registration with [EnvFromOS].
// [RelayMCP] and [Server.OnMCP] are not tied to Claude: any stdio MCP
// client, such as a Codex configuration, can run the same relay command.
//
// # Failing safe
//
// A missing or broken server never blocks or breaks Claude. Hooks print
// nothing and report the error. A PermissionRequest fails closed: the
// command prints a deny ([DenyPermission]), and the generated hook command
// carries a static deny too, for when the binary itself cannot run.
//
// # Types
//
// [HookInput], [HookOutput] and [HookEvent] are the typed hook I/O.
// [SanitizeStatus] and [SanitizeStopFailure] reduce untrusted JSON to an
// allowlisted snapshot.
//
// # Concurrency
//
// A [Server] and its callbacks are safe for concurrent use; callbacks run
// in their own goroutines. The zero Server is ready to use. The client
// functions are plain functions without shared state.
package hooks
