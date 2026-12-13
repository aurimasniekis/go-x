// Package headless runs Claude Code in print mode ("claude -p") and
// speaks its stream-json protocol: one-shot runs, multi-turn sessions, the
// control protocol, and permission, hook and in-process MCP callbacks. The
// CLI runs on this machine, over SSH or in a container, through
// [github.com/aurimasniekis/go-x/hostexec]. It uses the standard library,
// hostexec and the hook types of [github.com/aurimasniekis/go-x/claude/hooks]
// only.
//
// # Running claude
//
// A [Client] holds options for every call; its zero value runs "claude"
// from this machine's PATH. Three entry points start a process:
//
//   - [Client.Run] sends a prompt and returns the final [*Result].
//   - [Client.Query] sends a prompt and yields every [Message] as it
//     arrives.
//   - [Client.Start] returns a [*Session]: send prompts with
//     [Session.Send], read with [Session.Messages], [Session.Turn] or
//     [Session.Ask], and steer the run with control requests such as
//     [Session.Interrupt], [Session.SetModel] and [Session.MCPStatus].
//
// [Client.Command] returns the command line without running anything, and
// [Client.Version] runs "claude --version".
//
// # Options
//
// Options are functions ([Option]) given to [New] and to each call; a
// call's options apply after the Client's. Most map to one CLI flag
// (WithModel to --model, WithMaxTurns to --max-turns), and [WithArgs]
// passes flags this package does not know. Process options choose where
// and how claude runs: [WithHost], [WithBinary], [WithDir], [WithEnv],
// [WithAPIKey], [WithShutdownGrace]. Options marked "Experimental:" use
// flags and control requests that the CLI accepts but does not document;
// they may change or disappear with any CLI release.
//
// By default, claude runs with DISABLE_AUTOUPDATER=1 and without
// CLAUDECODE in its environment, so that a claude started from inside
// Claude Code does not refuse to run. Uploads ([WithConfigFS],
// [WithFiles]) copy an fs.FS to the target before claude starts.
//
// # Messages
//
// Every stream-json line decodes to a [Message]: [*SystemInit],
// [*AssistantMessage], [*UserMessage], [*Result], [*StreamEvent] and the
// other system events. Lines of a type this package does not know decode
// to [*Unknown], and every message keeps its exact line in Raw, so new CLI
// output is never lost. [Decode] decodes one line on its own.
//
// # Callbacks
//
// [WithPermissionHandler] answers permission prompts, [WithHook] runs Go
// functions as hooks, and [WithSDKMCPServer] serves an MCP server from
// this process. Each callback runs in its own goroutine with a context
// that is canceled when the CLI withdraws the request or the session ends.
// An MCP handler that also implements [MCPSessionFactory] gets a handler
// of its own per session, which can send the server's notifications to the
// CLI; github.com/aurimasniekis/go-x/mcpbridge serves an MCP Go SDK server
// this way.
//
// # Errors
//
// Errors wrap sentinels and types that callers can branch on:
// [ErrInvalidOption] for bad options, [ErrNotFound] when there is no
// claude, [*VersionError] for a CLI older than [WithMinVersion] asks,
// [*ExitError] when claude fails (wrapping [ErrUnsupportedFlag] or
// [ErrResumeFailed] when its standard error says so), [*ResultError] for a
// result that is an error, [ErrNoResult] when the output ends without a
// result, [*ControlError] when the CLI rejects a control request,
// [*DecodeError] and [ErrLineTooLong] for unreadable output,
// [ErrSlowConsumer] when nobody reads the messages, and [ErrClosed] after
// a session's input is closed. Each function's doc comment lists its own.
//
// # Stopping
//
// When ctx ends during Run or Query, or a Query loop breaks early, the
// process is stopped gracefully: an interrupt request, then the end of
// standard input, SIGTERM and SIGKILL, waiting the shutdown grace period
// ([WithShutdownGrace], [DefaultShutdownGrace]) before each step. Signals
// reach the process group, also on remote hosts. [Session.Close] does the
// same without the interrupt. No call returns before the process and its
// goroutines are gone.
//
// # Zero values and concurrency
//
// The zero Client is ready to use. A Client is safe for concurrent use. A
// Session's sending, control and lifecycle methods are safe for
// concurrent use; its messages have one reader at a time.
//
// # CLI versions
//
// The package needs claude [MinimumVersion] or later and is tested
// against [TestedVersion]. Nothing checks the version unless
// [WithMinVersion] asks for it. The headlesstest package provides a fake
// claude for tests.
package headless
