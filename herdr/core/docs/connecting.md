---
title: Connecting to a core
weight: 10
summary: "Dial the core of this machine, a socket, an SSH host or a container; when a core gets started for you and how to prevent it."
---

A `*core.Client` is one connection to one herdr-core process. There are
four ways to get one, and the right choice depends on where the core
runs and whether you are allowed to start it:

| Function | Reaches | Starts a core? |
| -------- | ------- | -------------- |
| `Dial` | this machine, socket resolved as hc does | never |
| `DialSocket` | this machine, a socket path you name | never |
| `DialCommand` | any `hostexec.Host`: this machine, SSH, a container | yes, unless `WithNoAutostart` |
| `NewClient` | any `io.ReadWriteCloser` you opened | never |

All of them perform the `hello` handshake before returning, so a
returned Client is ready and `Client.Hello` already says what the core
offers.

## This machine: Dial

`Dial` finds the socket exactly as hc does and connects to it:

```go
c, err := core.Dial(ctx)
if errors.Is(err, core.ErrNotRunning) {
    // Nothing listens: start one (hc server start, or core.CLI{}.StartServer).
    return err
}
if err != nil {
    return err
}
defer c.Close()
```

The session is `WithSession(name)`, else `HC_SESSION`, else `default`.
The socket path is resolved in this order (see `SocketPath`):

1. `HC_SOCKET`;
2. the `socket` key of `$XDG_CONFIG_HOME/herdr-core/config.toml`
   (default `~/.config`); a config that cannot be read or parsed is
   ignored, as hc ignores it;
3. `$XDG_RUNTIME_DIR/herdr-core/SESSION.sock`;
4. `/run/user/UID/herdr-core/SESSION.sock` when `/run/user/UID` exists;
5. `$XDG_STATE_HOME/herdr-core/SESSION/SESSION.sock` (default
   `~/.local/state`).

`WithLookupEnv` replaces `os.LookupEnv` for this resolution, which is
how you find another environment's socket, or test the logic, without
touching your process environment. `SocketPath` returns the path
without connecting:

```go
path, err := core.SocketPath("ci", nil) // nil: os.LookupEnv
```

`SocketPath`, and so `Dial`, fail with `ErrInvalid` for a session that
cannot be a folder name (`.`, `..`, control characters, or any of
`/ \ : * ? " < > |`) and with `ErrSocketPath` when the path is too long
for a Unix socket here: 103 bytes on macOS and the BSDs, 107 on Linux,
counting the holder socket hc puts beside it. That limit is why
[isolated cores](running-cores.md) want short directories.

## A socket path: DialSocket and hc-tcp1

`DialSocket` takes the path directly. The path may be a Unix socket, a
symbolic link to one, or an **hc-tcp1 record**: on hosts where Unix
sockets are blocked (some sandboxes), hc writes a 0600 file naming a
loopback port and a secret instead. `DialSocket` treats a record as hc
does: the record must be a regular file (not a link) owned by you, with
one link and no group or other permissions, in a real directory owned
by you that is not world-writable. It then connects to `127.0.0.1` on
that port and proves it knows the secret within 2 seconds. Nothing in
your code changes; the same call handles both.

| Error | Meaning |
| ----- | ------- |
| `ErrNotRunning` | nothing at the path, or the socket or port refuses connections |
| `ErrEndpoint` | a record that is malformed or fails its ownership or mode checks, a link to something other than a socket, or a failed loopback handshake |
| `ErrUnsupported` | not a Unix system: use `DialCommand` there |

A stale socket left by a crashed core gives `ErrNotRunning` (connection
refused), not a hang.

## Another machine: DialCommand

`DialCommand` runs `herdr-core connect` on a `hostexec.Host` and speaks
the protocol over the program's standard input and output. That is how
herdr-core itself reaches other machines, and it works anywhere hostexec
does:

```go
h, err := hostexec.SSH("deploy@build.example.com")
if err != nil {
    return err
}
defer h.Close()

c, err := core.DialCommand(ctx, h, core.WithNoAutostart())
if err != nil {
    return err
}
defer c.Close() // also ends the remote "herdr-core connect"
```

A container works the same way, with `hostexec.Docker("sandbox")` or
`hostexec.Podman(...)`; `nil` means this machine, which is also the way
to connect on Windows, where `Dial` and `DialSocket` are not available.

The program is found on the target as herdr-core's own remote line
finds it: `herdr-core` from `PATH`, else `~/.local/bin/herdr-core` (SSH
commands often run without the login shell's `PATH`), else `hc` from
`PATH`. When none is installed, the error wraps `hostexec.ErrNotFound`.
`WithConnectCommand("/opt/hc/bin/hc", "connect")` skips the lookup and
runs exactly what you give it; `WithSession` then adds nothing, so put
`--session` in the arguments yourself.

Transport failures (host key, authentication, an unreachable host) are
hostexec's errors, such as `*hostexec.TransportError`, wrapped (and
`hostexec.ErrAuth` or `hostexec.ErrHostKey` where they apply). With
`WithNoAutostart` they are reported as such, never as `ErrNotRunning`:
that error means the target answered and no core listens at the endpoint.

### Autostart and WithNoAutostart

`herdr-core connect` **starts a core when none is running**, and that
core inherits the environment of the connect command: for SSH, the
non-interactive SSH session's environment. Every terminal that core
starts later inherits it too, so a core started this way may lack the
`PATH`, locale or agent sockets a login session has. It also keeps
running after your program exits.

When starting a core is not your program's job, pass
`WithNoAutostart()`. `DialCommand` then first probes the target: it runs
a short `sh` script that prints `HOME`, the `XDG_*` directories,
`HC_SOCKET`, `HC_SESSION`, the user id and whether `/run/user/UID`
exists, resolves the session's endpoint from those exactly as
`SocketPath` does (reading the target's `config.toml` through the Host),
and checks that a socket or hc-tcp1 record exists there. If not, it
fails with `ErrNotRunning` and nothing is started.

The probe is best effort: an endpoint left behind by a crashed core
passes it, and `herdr-core connect` would then start a fresh core.
Start long-lived cores deliberately, with `hc server start` (a systemd
or launchd service) or `CLI.StartServer`.

### Sessions and environment on the target

```go
c, err := core.DialCommand(ctx, h,
    core.WithSession("ci"),                       // adds --session ci
    core.WithConnectEnv("XDG_RUNTIME_DIR=/run/ci"), // runs through env(1)
    core.WithNoAutostart(),
)
```

Without `WithSession`, no `--session` is passed and the far side's own
`HC_SESSION` applies. `WithConnectEnv` entries are put on the target's
command line through `env(1)`, so they are visible to other users of
that machine: never put secrets there. Their intended use is pointing hc
at an [isolated core](running-cores.md) with `Home.CLI(host).Env`. The probe of
`WithNoAutostart` takes these entries into account. Entries that are not
`NAME=value` fail with `ErrInvalid`.

## Your own transport: NewClient

`NewClient` speaks the protocol over any byte stream, for transports
`DialCommand` does not cover. It owns the connection from then on, and
closes it if the handshake fails:

```go
conn, err := h.DialUnix(ctx, "/run/user/1000/herdr-core/default.sock") // over SSH
if err != nil {
    return err
}
c, err := core.NewClient(ctx, conn)
```

## What the core offers

`Client.Hello` returns the core's answer to `hello`: its `Version`,
identity (`Core.ID`, `Core.Name`), `Methods` and `Features`.
`HasMethod("terminal.run")` and `Supports("put_chunks")` check them.
Typed methods check for themselves: a method the core does not list
fails with `ErrUnsupported` before anything is sent. Optional behaviours
are negotiated the same way: `Attach` only asks for size control when
the core lists `size_control`, and `Put` only sends in pieces when it
lists `put_chunks`.

The handshake fails with a `*core.Error` of kind
`KindUnsupportedGeneration` when the core speaks another protocol
generation (this package speaks `core.Generation`), and with an error
wrapping `ErrProtocol` for a malformed reply. `core.SchemaVersion` is
the herdr-core release the types were checked against.

## Calling as a terminal

When your program runs inside a herdr terminal, tell the core so with
`WithCaller`. The core then treats calls as coming from that terminal:
`Run` makes new terminals its children, reading a child marks its news
as seen, and a `Wait` after a `Send` from the same caller waits for that
send's turn. The caller goes with `Run`, `Get`, `Kill`, `Remove`,
`Read`, `Send`, `Wait`, `Keys` and `Attach`, the methods whose schema
takes one; `Interrupt`, `Keep`, `Label` and the rest have no caller
parameter in herdr-core's API and are sent without it. `CallerFromEnv` returns the address from
`HC_TERMINAL_ID`, but only when `HC_TERMINAL_SOCKET` names the core you
are connecting to:

```go
socket, ok := os.LookupEnv("HC_TERMINAL_SOCKET")
if !ok {
    return errors.New("not inside a herdr terminal")
}
c, err := core.DialSocket(ctx, socket, core.WithCaller(core.CallerFromEnv(os.LookupEnv, socket)))
```

## Lifetime and reconnecting

A Client is safe for concurrent use: calls, streams and subscriptions
share the one connection, and the core answers in any order. `Close`
ends it, fails pending calls with `ErrClosed` and ends every stream and
subscription. `Done` is closed when the connection ends for any reason,
and `Err` then says why: `ErrClosed` after `Close`, otherwise an error
wrapping `ErrConnectionLost` and the cause.

There is **no automatic reconnect**. When `Done` closes, dial again,
and take a fresh snapshot if you follow events: sequence numbers restart
with each core process, so old ones mean nothing to the new one.

```go
for {
    c, err := core.Dial(ctx)
    if err != nil {
        return err
    }
    err = follow(ctx, c) // returns when the connection ends
    c.Close()
    if ctx.Err() != nil {
        return ctx.Err()
    }
    log.Printf("core connection ended: %v; reconnecting", err)
    time.Sleep(time.Second)
}
```

Log records about protocol oddities (frames for unknown channels,
unreadable event lines) go to the logger given with `WithLogger`; by
default the Client is silent.

See also: [errors and cancellation](errors.md), the
[`DialCommand` example](examples.md), and the
[overview](_index.md).
