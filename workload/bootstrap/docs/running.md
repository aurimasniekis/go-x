---
title: The roles of the binary
weight: 20
summary: "Command lines, configuration documents, exit codes, and what exec keeps unchanged."
---

```text
bootstrap [exec] [--config DIR] [--] COMMAND [ARGUMENT...]
bootstrap hold
bootstrap probe [--input FILE]
bootstrap relay [--config DIR]
bootstrap pipe [--config DIR]
bootstrap version
```

`DIR` is `/run/bootstrap` by default. A command that is named like a role, or
begins with `-`, needs `exec --`; `bootstrap.Wrap` always writes it.

## Exit codes

| Code | Meaning |
| ---- | ------- |
| 125 | the bootstrap failed: usage, configuration, unknown protocol |
| 126 | the command was found and cannot be executed |
| 127 | the command was not found |
| 75 | `relay` only: its interface is gone; start it again |

Any other code of an `exec` workload is the command's own, except 2: the Go
runtime ends the binary with 2 when it cannot start, for example on a
`GOMEMLIMIT` that it cannot read. The command did not run then, but the code
looks like its own.

## exec

`exec` reads `config.json`, once, changes the environment and calls
`execve`. The command is then the same process: as process 1 it gets the
signals itself. Arguments, user, groups, capabilities, working directory, open
files, resource limits and the environment stay as they were, except for what
the document adds. Ignored and blocked signals are not all kept: see
[Limits](../README.md).

```json
{
  "protocol": 1,
  "env": {"HTTP_PROXY": "http://proxy.internal:3128"},
  "force": {"NO_PROXY": ""},
  "trust_dir": "/run/trust",
  "report": "/tmp/bootstrap-report.json"
}
```

| Field | Meaning |
| ----- | ------- |
| `env` | set unless the image or the user set the variable, even to nothing |
| `force` | set always |
| `trust_dir` | directory with `full.pem`, `extra.pem` and optionally `trust.p12`, as `pki/trust` writes them; the variables of its built-in adapters are pointed at them, except those already set; `JAVA_TOOL_OPTIONS` is instead extended with the trust store options |
| `report` | file to write the names of what was set, forced and kept, and warnings |

Write it with `bootstrap.Config.Marshal`. A missing document, an unknown
protocol or field, and a `trust_dir` without readable `full.pem` and
`extra.pem` end with 125, and the command does not run. A report that cannot
be written is a warning: the command runs. Without `trust.p12` Java gets no
variable, and the report says so.

The command can read the document, so it holds no secret. The report is
written where the workload can change it: do not decide anything from it.

PATH is searched as `execvp` does, with the PATH that the command gets. A
script without an interpreter line is not run through a shell.

## hold

Prints `bootstrap: holding` on standard error once SIGTERM and SIGINT stop it
with exit code 0, and then waits.

## probe

Reads one `probe.Input` as JSON from standard input, or from `--input`, and
writes the `probe.Output`. An input without targets ends with 125 and writes
nothing: nothing was checked. Exit code 0 means the probe ran, not that
isolation holds: read the levels. As in `isolation/probe`, a refused
connection to a prohibited target is `unknown`, never proof. Any other exit
code, or death by a signal, is no result.

### Kinds

The role runs the input with the `isolation/probe` that the binary was built
with, so it knows the kinds of that version, `bound_udp`, `bound_tcp`,
`bound_connect` and `vsock_any` among them. The
[probe guide](../../isolation/docs/probe.md) says what each tries, what its
outcomes mean and what it does not show.

A binary refuses the whole input when one target has a kind that it does not
know: exit code 125, and nothing on standard output. A binary built with
workload/bootstrap 0.1.0 does so for the four kinds above. A binary built with
workload/bootstrap 0.2.0 or older refuses an input with `payload` or `expect` in
the same way: exit code 125, and nothing on standard output. Rebuild and deliver
the new binary before you send any of these.

### What runs before the probe

The role drops no capability, sets no `no_new_privs` or system call filter,
closes no descriptor and sets no limit: it probes from where whoever started it
put it, which is the point. Neither does `exec`, so `exec -- bootstrap probe`
probes the same. The binary reaps no children of others, so as process 1, or
below an init that reaps, `vsock_any` gets the exit status of its own child
processes.

On amd64 a limit on processes that stops those children gives `error`, not
`blocked`. A limit that does not leave the Go runtime its threads ends the
binary itself, without output.

### Time

The role sets no deadline. Each target takes up to `timeout_ms` (2000 by
default, at most 60000), 16 targets at a time, so allow at least that much for
every 16 targets, and time to start the binary. A `bound_udp`, `bound_tcp`,
`bound_connect` or `vsock_any` target can take all of it, and a link-local one
needs `"timeout_ms": 5000` or more. A prohibited target needs at least 1500 ms
for its timeout to count. The output is written once every target is done: a
caller that stops the process earlier gets none.

## relay

Reads `relay.json` from its configuration directory:

```json
{
  "protocol": 1,
  "listen": "10.90.0.2",
  "ports": [80, 443],
  "dns": true,
  "gateway": "gateway.example.com:7443"
}
```

Beside it lie `gateway.pem`, the CA certificates that verify the gateway, and
`token`. Both names can be changed with `roots_file` and `token_file`;
`server_name` and `sources` are those of `relay.ClientConfig`, whose
defaults and checks apply. `gateway_socket` is a Unix socket to dial instead of
`gateway`; see [a workload without a network](no-network.md). A binary built
with workload/bootstrap 0.3.0 or older refuses a document with it, with exit
code 125.

- **The directory must be out of the workload's reach.** Run the relay in its
  own container. The token is what the gateway trusts, and the token file is
  read for every stream.
- **Renew the token** by replacing the file, best by renaming a new one over
  it.
- `relay.Run` binds to the interface of `listen` and fails when it cannot.
  When that interface is lost it ends with exit code 75. The relay does not
  restart itself: whatever supervises it should.
- SIGTERM and SIGINT end it with exit code 0.

For what the relay itself guarantees and does not, see the
[network/relay documentation](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/relay).

## pipe

Reads `pipe.json` from its configuration directory, listens on a Unix socket and
copies the bytes of every connection to one new TCP connection, and back. It
reads no token and no certificate.

| Field | Meaning | Default |
| ----- | ------- | ------- |
| `socket` | the path to listen on: clean, absolute, at most 107 bytes | required |
| `address` | the one `host:port` to dial | required |
| `max_connections` | connections open at once, at most 65536 | 1088 |
| `idle_timeout_ms` | closes a connection with no byte in either direction | 65 minutes |
| `dial_timeout_ms` | bounds one dial | 10 seconds |
| `shutdown_timeout_ms` | time for open connections after a signal | 5 seconds |

A zero or missing limit is its default; none can be switched off, and no time is
longer than a day. A list of addresses, a member that appears twice and an
unknown field end with 125.

The directory of the socket must belong to the user of the role and have no
permission for group and others. The socket gets mode 0600. A socket already at
the path is removed; anything else there ends with 125.

When one side ends its sending direction, the pipe passes that on and keeps
copying the other one. A connection that breaks is closed on both sides.

The role prints `bootstrap: piping` on standard error once it accepts
connections. Failures to dial are logged at most once a minute.

A binary built with workload/bootstrap 0.3.0 or older has no `pipe` role: it
takes the word for a command of `exec`, and ends with 125 when there is no
`config.json` in `/run/bootstrap`.
