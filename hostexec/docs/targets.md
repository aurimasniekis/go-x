---
title: Choosing a target
weight: 10
summary: "Local, SSH, Docker, Podman and throwaway containers: what each constructor needs on both machines, which options it takes, and how to chain a container behind an SSH server."
---

Every target is a `*hostexec.Host` with the same methods, so the choice of
target is made once, where the Host is built, and the rest of the program
does not care. This page covers what each constructor does, what it needs,
and the options that matter.

| Constructor | Reaches | Runs programs through | Close |
| ----------- | ------- | --------------------- | ----- |
| zero `Host`, `Local` | this machine | `os/exec` | nothing to do |
| `SSH` | a server | the system `ssh` client | stops the shared connection |
| `Docker`, `Podman` | a running container | `docker exec` / `podman exec` | nothing to do |
| `StartContainer` | a new container | `docker exec` / `podman exec` | removes the container |

No constructor connects. `SSH`, `Docker`, `Podman` and `Local` only check
their arguments; `StartContainer` runs the engine once to start the
container. Call `Host.Connect` if you want reachability and authentication
problems to show up at a known point instead of on the first command.

## The local machine

```go
var h hostexec.Host // ready to use

h := hostexec.Local(
    hostexec.WithEnv("LANG=C.UTF-8"),
    hostexec.WithUnset("ANTHROPIC_API_KEY"),
    hostexec.WithDir("/srv/project"),
    hostexec.WithLogger(logger),
)
```

`Local(opts...)` is the zero Host plus options. Programs inherit this
process's environment (minus `WithUnset` names, plus `WithEnv` entries) and
start in this process's working directory unless `WithDir` or `Cmd.Dir` says
otherwise. Each program gets a process group of its own, so `Cmd.Signal`
and cancellation reach its children too.

Add `WithParentDeathSignal(syscall.SIGKILL)` to `Local` so the kernel
signals each program when this process dies and children do not outlive a
crashed parent. It uses Linux's `PR_SET_PDEATHSIG` and is a no-op on other
platforms. Caveat: the signal is tied to the OS thread that started the
program, not the process, so it also fires if the Go runtime retires that
thread. hostexec does not lock the thread; if you need a strict guarantee,
start commands from a goroutine that called `runtime.LockOSThread` and
stays locked.

The options in the first block work on every target. They are of type
`Option`; each constructor's option type tells you what it accepts:

| Option type | Accepted by |
| ----------- | ----------- |
| `Option` (`WithEnv`, `WithUnset`, `WithDir`, `WithLogger`) | every constructor |
| `LocalOption` (`WithParentDeathSignal`) | `Local` |
| `RemoteOption` (`WithUser`) | `SSH`, `Docker`, `Podman`, `StartContainer` |
| `SSHOption` (`WithPort`, `WithIdentityFile`, ...) | `SSH` |
| `ContainerOption` (`WithEngineHost`, `WithEngineArgs`, `WithEngineBinary`) | `Docker`, `Podman`, `StartContainer` |
| `StartOption` (`WithVolume`, `WithNetwork`, `WithContainerName`, `WithRunArgs`) | `StartContainer` |

Passing an SSH option to `Docker` is a compile error, not a runtime
surprise.

`WithLogger` takes a `*slog.Logger` and writes debug records of what the
Host starts: the ssh or engine arguments, the program's arguments, and the
names of the environment variables it sets, never their values. Without a
logger the Host is silent.

## SSH

```go
h, err := hostexec.SSH("deploy@build.example.com",
    hostexec.WithPort(2222),
    hostexec.WithIdentityFile(keyPath),
    hostexec.WithKnownHostsFile(knownHostsPath), // pin the server's key
)
if err != nil {
    return err // fs.ErrInvalid: bad destination or option
}
defer h.Close()

if err := h.Connect(ctx); err != nil {
    return err // *TransportError, maybe wrapping ErrAuth or ErrHostKey
}
```

`SSH` drives the `ssh` binary found in this process's `PATH` (or the one
named by `WithSSHBinary`). That has two consequences:

- Everything you configured for OpenSSH applies: `~/.ssh/config` aliases,
  `ProxyJump`, keys, certificates and the agent (`SSH_AUTH_SOCK` of this
  process). The destination is passed to ssh unchanged, so an alias,
  `user@host` or `ssh://user@host:port` all work.
- Authentication must be non-interactive. The Host runs ssh with
  `BatchMode=yes`, so a password prompt or an encrypted key without an
  agent fails with `ErrAuth` instead of hanging.

Defaults, all overridable:

| Setting | Default | Option |
| ------- | ------- | ------ |
| Host keys | must already be known (`StrictHostKeyChecking=yes`) | `WithHostKeyPolicy(HostKeyAcceptNew)`, `WithKnownHostsFile` |
| Connect timeout | 10s | `WithConnectTimeout` |
| Keepalive | every 15s, give up after 4 misses | `WithKeepAlive` |
| Connection sharing | one ControlMaster for all commands | `WithoutMultiplexing` |
| Idle shared connection | closed after 60s | `WithControlPersist` |
| Configuration | the user's | `WithConfigFile("/dev/null")` for none |
| Login user | from the destination or configuration | `WithUser` |

The Host never allocates a terminal and turns off agent, X11 and port
forwarding. `WithSSHOption(key, value)` passes any other `-o` option; it
comes before the Host's own, and ssh keeps the first value it sees, so it
overrides them. It is the only way to turn host-key checking off
(`StrictHostKeyChecking=no`), which accepts any server and so any
man-in-the-middle: prefer `WithKnownHostsFile` with the server's key.

### The shared connection

All commands of one SSH Host, including concurrent ones and the file
operations, share one multiplexed connection: the first use starts an ssh
ControlMaster with a control socket in a private directory under the
temporary directory, and later commands open sessions over it. That makes
each command cost one round trip instead of a full handshake.

`Close` stops the master (`ssh -O exit`) and removes the directory.
Programs still running over the connection lose it. If your process
crashes without calling `Close`, the master exits by itself once it has
been idle for the `WithControlPersist` time.

Some servers limit sessions per connection (`MaxSessions`, 10 by default in
OpenSSH) or refuse multiplexing. Commands beyond the limit, or on a
refusing server, fail with a `*TransportError`; there is no silent
fallback to separate connections. Use `WithoutMultiplexing` there, or keep
the number of concurrent commands below the limit. Without multiplexing
every command opens its own connection, and `Connect` runs `true` to test
one.

### What the server needs

The login shell can be anything (bash, zsh, fish, csh): the remote command
hands control to `/bin/sh` at once. The server needs a POSIX `/bin/sh` and
`dd` to run programs; signals and cancellation use `kill`; file
operations use `cat`, `chmod`, `mkdir`, `mktemp`, `mv`, `readlink`, `rm`,
`rmdir` and `wc`, and `WriteFS` also needs `tar`. `DialUnix` needs
stream-local forwarding (`AllowStreamLocalForwarding`, on by default).
Nothing is installed on the server.

Programs run in a non-interactive session, which often has a minimal
`PATH`: tools installed under the home directory may not be found. Use
`Host.LookPath` to check, and an absolute path or `WithEnv("PATH=...")` to
fix it.

## Existing containers: Docker and Podman

```go
web, err := hostexec.Docker("web",
    hostexec.WithUser("app"),      // exec -u; a name or UID[:GID]
    hostexec.WithDir("/srv/app"),
)
```

`Docker(name)` and `Podman(name)` run programs with `exec -i` in a container
that must already be running; the argument is a name or an ID. Programs
run as the container's user unless `WithUser` says otherwise, in the
image's working directory unless `WithDir` does, with the container's
environment. The container needs `/bin/sh` and `dd`, and the tools listed
for SSH for file operations; BusyBox (Alpine) is enough. Distroless images
without a shell do not work.

The engine client is `docker` or `podman` in the `PATH` of the machine that
runs it; `WithEngineBinary` names another one, and `WithEngineArgs` adds
global options before the subcommand:

```go
h, err := hostexec.Docker("web", hostexec.WithEngineArgs("--context", "staging"))
h, err := hostexec.Podman("web", hostexec.WithEngineArgs("--connection", "build"))
```

`Close` on an existing container does nothing to it.

## Throwaway containers: StartContainer

```go
box, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, "alpine:3",
    hostexec.WithContainerName("build-"+jobID),
    hostexec.WithNetwork("none"),
    hostexec.WithVolume(checkout+":/src:ro"),
    hostexec.WithRunArgs("--memory", "1g", "--pids-limit", "256"),
    hostexec.WithDir("/src"),
)
if err != nil {
    return err // the engine's *ExitError with its stderr, or a *TransportError if the client is missing
}
defer box.Close() // rm -f
```

`StartContainer` runs

```sh
<engine> run -d --rm --init [--name N] [--network N] [-v V]... [run args] IMAGE sleep infinity
```

and returns a Host for the new container. The image needs `sleep` that
accepts `infinity` (GNU coreutils and BusyBox do), `/bin/sh` and `dd`.
`--init` puts a small init at PID 1 that reaps orphaned processes. `ctx`
bounds the start only; the container lives until `Close`.

If the process dies without calling `Close`, the container keeps running
`sleep infinity`. Give it a recognizable name (`WithContainerName`) or a
label (`WithRunArgs("--label", "owner=ci")`) so a cleanup job can find it.
`WithRunArgs` values appear on the engine's command line, so never pass
secrets there: use `Cmd.Env` or `WithEnv` for the programs instead.

`Host.String` of a started container shows the name you gave it with
`WithContainerName` (`docker:build-1234`), or else the first 12
characters of its ID (`docker:3f2a9c1b7e44`), as `docker ps` does.

A missing `docker` or `podman` client makes `StartContainer` (and
`Close`) return a `*TransportError`, not `ErrNotFound`, as for `Docker`
and `Podman` Hosts; see [Errors](errors.md#transporterror).

## Chaining: a container behind an SSH server

`WithEngineHost(h)` runs the engine client on another Host instead of this
machine. The common case is a container on a server you reach over SSH:

```go
server, err := hostexec.SSH("deploy@build.example.com")
if err != nil {
    return err
}
defer server.Close()

app, err := hostexec.Docker("app", hostexec.WithEngineHost(server))
if err != nil {
    return err
}
out, err := app.Command("cat", "/etc/os-release").Output(ctx)
```

Every program in `app` now runs as `docker exec` on the server, over the
server's shared SSH connection. Environment values stay off every command
line on both hops. `app.String()` is `docker:app@ssh:deploy@build.example.com`.
Closing `app` does not close `server`; close both, the container Host
first. `StartContainer` takes the same option, to start throwaway
containers on the server.

The alternative is the engine's own remote support, `WithEngineArgs("-H",
"ssh://deploy@build.example.com")` for Docker or `--connection` for Podman,
which keeps the client on this machine. Use `WithEngineHost` when the
server has the engine but you cannot or do not want to expose its API.

## Via: the target as a shell command line

Some tools want a command line that reaches a target, rather than a Go
value. `Host.Via` returns one: a POSIX shell command to which a shell line,
as one more word, is appended.

| Target | `Via` returns |
| ------ | ------------- |
| SSH | `ssh <the Host's options> -- DEST` |
| Docker, Podman | `docker exec -i [-u USER] NAME /bin/sh -c` |
| local, or a container with `WithEngineHost` | `errors.ErrUnsupported` |

The easiest way to append the line without quoting it yourself is to pass
it as a positional parameter:

```go
via, err := h.Via()
if err != nil {
    return err
}
line := `cd /srv/app && git rev-parse HEAD`
out, err := exec.CommandContext(ctx, "/bin/sh", "-c", via+` "$1"`, "sh", line).Output()
```

The SSH command line carries the Host's options but not its private
control socket, so it opens its own connection and keeps working after
`Close`. It carries no environment: `WithEnv` and `WithDir` do not apply
to programs started through `Via`.

See the [Via example](examples.md) for the exact strings, and
[Running commands](running-commands.md) for what a Host does with each
program.
