---
title: Commands and exit codes
weight: 1
summary: "Structure a main with Main, Dispatch, exit codes, and the version and healthcheck commands."
---

## A main with subcommands

`Dispatch` routes the first argument to a `Command`; each command parses
its own flags with the standard `flag` package. A missing or unknown
command is a usage error (exit 2) that lists the commands; `help`, `-h`
and `--help` print the list and succeed; `help <command>` ignores the
argument and prints the same list (use `<command> -h` for a command's flags).

## Exit codes

Return errors; do not call `os.Exit` in commands.

| Error | Exit code |
| ----- | --------- |
| nil | 0 |
| `*ExitError` | its `Code`; a bare one (nil `Err`) prints nothing, a wrapped one prints the outer message |
| wraps `ErrUsage` | 2 |
| wraps `context.Canceled` | 130; `Main` uses 128 plus the signal number when a signal caused it (130 SIGINT, 143 SIGTERM) |
| anything else | 1 |

## Signals

`Main` cancels the context on the first SIGINT or SIGTERM (`WithSignals`
changes the set; `WithSignals()` with no arguments disables signal
handling entirely). Shut down when `ctx.Done()` closes and return
`ctx.Err()` or nil. After the first signal the default behavior is
restored, so a second Ctrl-C or SIGTERM ends the process at once even if
shutdown hangs.

When a signal canceled the context and your function returns a
`context.Canceled` error, `Main` prints nothing and exits 128 plus the
signal number: 130 for SIGINT, 143 for SIGTERM (what `docker stop` and
Kubernetes send). `Execute` likewise stays quiet about a `context.Canceled`
error returned after its context was canceled, and returns 130.

## Version and healthcheck

`VersionCommand(info)` prints `buildinfo.Print` output, JSON with `-json`.
Pass the values from your own `main` (`buildinfo.Read`).

`HealthcheckCommand(defaultURL)` exits non-zero unless the endpoint answers
2xx, with `-timeout` (default 5s). It exits 1 when unhealthy and 2 for a usage mistake (missing URL, bad
timeout or flag). Docker reserves healthcheck exit code 2, so treat a 2 as a
misconfigured `HEALTHCHECK` line rather than an unhealthy service. Use it as
the container healthcheck:
`HEALTHCHECK CMD ["/app", "healthcheck"]`.

## Testing

Call `Execute` with buffers and a test context; cancel the context to test
shutdown without signals.
