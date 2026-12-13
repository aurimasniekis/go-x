# cli

The boring `main` for a command: a signal-aware entry point, exit codes,
subcommand dispatch and ready-made `version` and `healthcheck` commands.
Standard library plus `buildinfo` and `health`; no command framework.

## Install

```sh
go get github.com/aurimasniekis/go-x/cli
```

## Usage

```go
func main() {
    cli.Main(cli.Dispatch(
        cli.Command{Name: "serve", Summary: "run the server", Run: serve},
        cli.VersionCommand(buildinfo.Read("app", version, commit, date)),
        cli.HealthcheckCommand("http://127.0.0.1:8080/readyz"),
    ), cli.WithName("app"))
}

func serve(ctx context.Context, args []string, stdout, stderr io.Writer) error {
    // ctx is canceled on SIGINT or SIGTERM
    return nil
}
```

`cli.Main` exits with `cli.ExitCode(err)`: 0 for nil, the code of an
`ExitError`, 2 for `ErrUsage`, 130 for a canceled context (128 plus the signal number when `Main` received one, so 143 for SIGTERM), 1 otherwise. A second signal ends a hung shutdown.
Errors are printed to stderr as `name: message`. `cli.Execute` is the same
without `os.Exit` and signals, so tests run commands with buffers.

`healthcheck` probes `-url` (or its argument, or the default URL) with
`health.Probe`, which suits container `HEALTHCHECK` in images without curl.

## Docs

- [Guides](docs/) in this module: [commands and exit codes](docs/commands.md).
- API reference: <https://pkg.go.dev/github.com/aurimasniekis/go-x/cli>
