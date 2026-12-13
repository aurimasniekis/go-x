// Package cli is the boring main for a command: it runs your function
// with a signal-aware context, maps its error to an exit code, dispatches
// subcommands and provides ready-made version and healthcheck commands.
//
// A program's main shrinks to:
//
//	func main() {
//		cli.Main(cli.Dispatch(
//			cli.Command{Name: "serve", Summary: "run the server", Run: serve},
//			cli.VersionCommand(buildinfo.Read("app", version, commit, date)),
//			cli.HealthcheckCommand("http://127.0.0.1:8080/readyz"),
//		), cli.WithName("app"))
//	}
//
// [Main] cancels the context on SIGINT or SIGTERM, prints the returned
// error to stderr and exits with [ExitCode] of it: 0 for nil, the code of
// an [ExitError], 2 for [ErrUsage], 130 for a canceled context (128 plus
// the signal number when a signal caused it, so 143 for SIGTERM) and 1
// otherwise. After the first signal the default behavior returns, so a
// second signal ends a hung shutdown. [Execute] does the same without os.Exit, with explicit
// streams and context, for tests.
//
// A [Func] is the shape of a program body and of every command. Use
// [Dispatch] to route the first argument to a [Command]; the standard
// library flag package parses the rest.
//
// Everything here is safe for concurrent use; the package keeps no state.
package cli
