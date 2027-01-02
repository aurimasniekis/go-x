# workload/bootstrap

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/workload/bootstrap.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/bootstrap)

The helper binary inside isolated workloads, how to build it, and how to pick
the right one. One static binary, for linux/amd64 and linux/arm64:

| Role | What it does |
| ---- | ------------ |
| `exec` (default) | Reads a configuration directory, sets environment variables and replaces itself with the workload's command |
| `hold` | Keeps a network namespace alive until a signal |
| `probe` | Runs [isolation/probe](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/isolation/probe) on JSON input, with every [kind](docs/running.md) it has |
| `relay` | Runs [network/relay](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/relay) from a configuration directory |
| `pipe` | Copies a Unix socket to one TCP address: the way out of a [workload without a network](docs/no-network.md) |
| `version` | Prints version, protocol and platform |

It isolates nothing. The `exec` role only prepares the environment of a
command: without it the command gets less, not more.

## Install

```sh
go get github.com/aurimasniekis/go-x/workload/bootstrap@latest
go get -tool github.com/aurimasniekis/go-x/workload/bootstrap/cmd/bootstrapbuild
```

## Usage

Build the binaries once, in your module:

```sh
go tool bootstrapbuild -out bin
```

Then carry them in your program and hand the right one to the platform:

```go
//go:embed bin
var bin embed.FS

sub, err := fs.Sub(bin, "bin")
provider, err := bootstrap.FromFS(sub) // checks every file

injection := bootstrap.Injection(provider, "/run/bootstrap/bin")
config, err := bootstrap.Config{TrustDir: "/run/trust"}.Marshal()
// Put config at /run/bootstrap/config.json and the trust files in /run/trust,
// both read-only, then:
launch.Inject = append(launch.Inject, injection)
launch.Wrap = bootstrap.Wrap(injection.Path)
```

## Guides

- [Building and delivering the binary](docs/building.md): the build command,
  what is checked, and other providers.
- [The roles](docs/running.md): command lines, configuration documents, exit
  codes, and what `exec` keeps unchanged.
- [A workload without a network](docs/no-network.md): the relay on the
  loopback, the pipe role, and what a platform has to provide.

## Limits

- **Ignored signals.** The binary is a Go program, and the Go runtime takes
  over signal handling when it starts. Of the signals that whoever starts
  `exec` had set to ignore, SIGHUP, SIGINT, SIGCONT, SIGTSTP, SIGTTIN and
  SIGTTOU stay ignored in the command. Others, SIGQUIT, SIGTERM and SIGUSR1
  among them, are back at their default. A command whose starter left the
  signals at their defaults sees no difference.
- **Blocked signals.** The Go runtime also unblocks many signals that the
  starter of `exec` had blocked, SIGHUP, SIGINT, SIGQUIT and SIGTERM among
  them. SIGUSR1, SIGUSR2, SIGALRM and SIGPIPE stay blocked.
- **Exit code 2.** A command's own exit code comes through, but the Go runtime
  also ends the binary with 2 when it cannot start. The command did not run
  then.
- **Environment.** Of two variables with the same name only the first is kept,
  and an entry that is empty is dropped. A value of `GOMEMLIMIT` that the Go
  runtime cannot read stops the binary, with exit code 2, before it starts the
  command.
- **Not signed.** The manifest and [Verify](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/bootstrap#Verify)
  find damaged and mixed-up files. They do not say who built a file.
- The `probe` role sets no deadline of its own; the caller's has to fit the
  input's timeouts.
- The `relay` role does not report when it listens, or whether the gateway
  accepts its token.
- The `pipe` role has [limits of its own](docs/no-network.md); SELinux
  is not tested.
- The tests run the binary of the machine's own architecture. The other one is
  built and inspected, not run.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
