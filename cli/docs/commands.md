---
title: Commands and exit codes
weight: 1
summary: "Structure a main with Main, Dispatch, exit codes, and the version and healthcheck commands."
---

## A main with subcommands

`Dispatch` routes the first argument to a `Command`; each command parses
its own flags with the standard `flag` package. A missing or unknown
command is a usage error (exit 2) that lists the commands; `help`, `-h`
and `--help` print the list and succeed.

## Exit codes

Return errors; do not call `os.Exit` in commands.

| Error | Exit code |
| ----- | --------- |
| nil | 0 |
| `*ExitError` | its `Code` (a nil `Err` prints nothing) |
| wraps `ErrUsage` | 2 |
| wraps `context.Canceled` | 130 |
| anything else | 1 |

## Signals

`Main` cancels the context on SIGINT and SIGTERM (`WithSignals` changes
that). Shut down when `ctx.Done()` closes and return `ctx.Err()` or nil.

## Version and healthcheck

`VersionCommand(info)` prints `buildinfo.Print` output, JSON with `-json`.
Pass the values from your own `main` (`buildinfo.Read`).

`HealthcheckCommand(defaultURL)` exits non-zero unless the endpoint answers
2xx, with `-timeout` (default 5s). Use it as the container healthcheck:
`HEALTHCHECK CMD ["/app", "healthcheck"]`.

## Testing

Call `Execute` with buffers and a test context; cancel the context to test
shutdown without signals.
