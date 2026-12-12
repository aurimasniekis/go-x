---
title: Errors and troubleshooting
weight: 60
summary: "Which error each failure returns, the order to check them in, what ExitError and TransportError carry, and fixes for common SSH and container problems."
---

hostexec separates three kinds of failure that `os/exec` never had to tell
apart: the program ran and failed, the program could not be started, and
the target could not be reached at all. Each has its own error, and all of
them are wrapped, so test them with `errors.Is` and `errors.As` (or
`errors.AsType`), never by comparing strings.

## What each failure returns

| What happened | Error | Test with |
| ------------- | ----- | --------- |
| The program ran and exited non-zero, or was killed | `*ExitError` | `errors.AsType[*hostexec.ExitError]` |
| The program (or the file given to `LookPath`) is not in the target's `PATH` | wraps `ErrNotFound` | `errors.Is(err, hostexec.ErrNotFound)` |
| `Cmd.Dir` does not exist | `*fs.PathError`, `Op` `"chdir"` | `errors.Is(err, fs.ErrNotExist)` |
| Bad input: empty `Args`, a NUL byte, a bad variable name, a relative path, a malformed option | wraps `fs.ErrInvalid` | `errors.Is(err, fs.ErrInvalid)` |
| ssh or the engine client failed: unreachable, refused, container gone, client missing | `*TransportError` | `errors.AsType[*hostexec.TransportError]` |
| ssh could not authenticate | `*TransportError` wrapping `ErrAuth` | `errors.Is(err, hostexec.ErrAuth)` |
| ssh rejected the host key | `*TransportError` wrapping `ErrHostKey` | `errors.Is(err, hostexec.ErrHostKey)` |
| The context ended | wraps `ctx.Err()` | `errors.Is(err, context.DeadlineExceeded)` |
| The Host was closed | wraps `ErrClosed` | `errors.Is(err, hostexec.ErrClosed)` |
| A file operation failed | wraps `*fs.PathError` | `errors.Is` with `fs.ErrNotExist`, `fs.ErrExist`, `fs.ErrPermission`, ... |
| Not possible here: non-Unix platform, unsupported signal, `DialUnix` in a container, `Via` locally | wraps `errors.ErrUnsupported` | `errors.Is(err, errors.ErrUnsupported)` |
| `Cmd.Signal` after the program exited | `os.ErrProcessDone` | `errors.Is(err, os.ErrProcessDone)` |

Programming mistakes with a `Cmd` (calling `Start` twice, `Wait` before
`Start`, a pipe after `Start`, `Output` with `Stdout` set) return plain
errors that are not meant to be handled, only fixed.

## Check in this order

Errors can wrap more than one of these. A canceled program's error wraps
the context's error and, if the program exited non-zero, its
`*ExitError`; after a forced kill of a remote client it wraps a
`*TransportError` instead. A `*TransportError` keeps the client's own
exit status in its `Err` field but does not unwrap to it, so
`errors.As(err, &exitErr)` never matches a client that failed to connect:
an `*ExitError` in the chain is always the program's. The one overlap left
is a connection that breaks while the program runs, which ssh reports as
exit status 255 (see [ExitError](#exiterror)). Check the context first,
then the transport, then the program:

```go
err := cmd.Run(ctx)
if err == nil {
    return nil
}
if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
    return fmt.Errorf("stopped: %w", err)
}
if te, ok := errors.AsType[*hostexec.TransportError](err); ok {
    switch {
    case errors.Is(err, hostexec.ErrAuth):
        return fmt.Errorf("log in to %s: check the key and agent: %w", te.Host, err)
    case errors.Is(err, hostexec.ErrHostKey):
        return fmt.Errorf("verify the host key of %s: %w", te.Host, err)
    }
    return fmt.Errorf("reach %s (%s): %w", te.Host, te.Op, err) // often retryable
}
if errors.Is(err, hostexec.ErrNotFound) {
    return fmt.Errorf("install the program on the target: %w", err)
}
if ee, ok := errors.AsType[*hostexec.ExitError](err); ok {
    return fmt.Errorf("program failed with %d: %s", ee.Code, ee.Stderr)
}
return err
```

The same order works for file operations: their `*fs.PathError` wraps a
`*TransportError` when the target was unreachable.

## ExitError

| Field | Holds |
| ----- | ----- |
| `Code` | the exit status; 128+n for death by signal n (locally and in containers) |
| `Signal` | the signal's name, such as `"TERM"`, when known; only the local backend knows it |
| `Stderr` | the last 64 KiB of standard error, filled by `Output` when `Stderr` was unset; nil otherwise |

Over SSH, OpenSSH reports a program killed by a signal as 255, the same
code it uses when the connection breaks. Once the program has started,
hostexec passes ssh's exit status on unchanged: a connection lost mid-run
(keepalives timed out, the server rebooted, `Host.Close` stopped the
shared connection) is an `*ExitError` with `Code` 255, not a
`*TransportError`. ssh's own message, if it printed one, went to your
`Stderr` writer with the program's output. Treat 255 over SSH as "the
program died or the connection dropped", and do not use 255 as a
meaningful exit code in your own programs.

In a container, the engine client passes the program's status on too. A
container that is stopped or removed while the program runs kills it, and
the client exits 137, as for a program killed with SIGKILL.

`ExitError.Error` returns `hostexec: exit status N`, plus
`(signal NAME)` when the signal is known. It does not include `Stderr`;
add it to your message yourself, trimmed as you see fit.

## TransportError

| Field | Holds |
| ----- | ----- |
| `Host` | the target, as `Host.String` returns it: `ssh:deploy@build.example.com`, `docker:web` |
| `Op` | what failed: `"connect"`, `"start"`, `"wait"`, `"signal"`, `"dial"` or `"close"` |
| `Stderr` | what the client printed before the program started, at most 64 KiB |
| `Err` | `ErrAuth` or `ErrHostKey` when recognized, else the client's `*ExitError` (its own exit status, hidden from `errors.As`) or start error |

`Error` includes the last non-empty line of `Stderr`, which is usually the
client's explanation, for example
`hostexec: ssh:deploy@build.example.com: connect: hostexec: authentication failed: deploy@build.example.com: Permission denied (publickey).`

The `Op` tells you how far things got:

- `connect`: starting the shared SSH connection (in `Connect` or on first
  use) failed. Nothing ran.
- `start`: the client could not be started (it is missing), or it ran
  but the program did not start. Nothing ran, except possibly login
  scripts. `StartContainer` uses it too when the engine client is
  missing; its `Host` is then the engine and the requested name, such as
  `docker:build-1` or `docker`, since no container exists yet.
- `wait`: the client was killed by a signal after the program started,
  for example after cancellation. The program may have done part of its
  work, and over SSH or in a container it may still be running. A
  connection that merely breaks is not reported here; see
  [ExitError](#exiterror).
- `signal`: `Cmd.Signal`, or the delivery of `Cmd.CancelSignal` on
  cancellation, could not reach the target to run `kill`. The program
  did not get the signal and may still be running.
- `dial`: `DialUnix` over SSH failed in `ssh -W`.
- `close`: `Host.Close` could not stop the shared SSH connection, or the
  engine client needed to remove a `StartContainer` container is missing.

`ErrAuth` and `ErrHostKey` are recognized from ssh's English messages
(`Permission denied (`, `Too many authentication failures`,
`Host key verification failed`, `REMOTE HOST IDENTIFICATION HAS CHANGED`),
so recognition is best effort; anything else stays the client's error,
with its text in `Stderr`.

A missing ssh, docker or podman binary is a `*TransportError` with `Op`
`"connect"`, `"start"` or `"close"`, deliberately not `ErrNotFound`, which
means the program you asked for is missing on the target. That holds for
every Host and for `StartContainer`, also when the engine runs on another
Host (`WithEngineHost`) and the client is missing there.

## Where login noise goes

Over SSH the login shell may print things before your program starts: a
message of the day, `echo` lines in `.bashrc`, warnings. The remote
bootstrap prints a random marker just before it starts the program, and
hostexec splits the streams there:

- standard output before the marker is dropped, so your program's output
  (and a `Conn`'s byte stream) starts with its own first byte;
- standard error before the marker is kept aside. If the program starts,
  it is discarded; if it does not, it becomes `TransportError.Stderr`.

Your `Stderr` writer therefore only ever receives the program's own
standard error.

## Troubleshooting

**`ErrAuth` over SSH.** The Host runs ssh with `BatchMode=yes`: no
password or passphrase prompts. Load the key into an agent that this
process can reach (`SSH_AUTH_SOCK`), or pass an unencrypted key or a
certificate with `WithIdentityFile`. With many keys in the agent, a server
can give up before the right one (`Too many authentication failures`);
`WithIdentityFile` offers only the given key.

**`ErrHostKey`.** Under the default `HostKeyStrict` the server's key must
already be in a known-hosts file. Add it after checking its fingerprint,
pin it with `WithKnownHostsFile`, or use `HostKeyAcceptNew` to record it on
first contact (which trusts whoever answers that first time). A changed
key always fails: find out why before you remove the old entry.

**A program works interactively but `ErrNotFound` over SSH.** The
non-interactive session reads fewer startup files, so `PATH` is shorter.
Run `h.LookPath(ctx, "tool")` to see, then use an absolute path or set
`PATH` with `WithEnv`.

**Concurrent commands fail over SSH.** The server limits sessions per
connection (`MaxSessions`, 10 by default). Run fewer at once, raise the
limit, or use `WithoutMultiplexing`.

**`DialUnix` over SSH fails with `dial`.** The server must allow
stream-local forwarding (`AllowStreamLocalForwarding`), and the login user
must be allowed to connect to the socket.

**Container errors with `Op` `"start"`.** Read `TransportError.Stderr`:
`No such container` (wrong name, or it was removed), `is not running`,
`Cannot connect to the Docker daemon` (engine down or wrong context, see
`WithEngineArgs`), or a message that `/bin/sh` was not found (an image
without a shell, such as a distroless one, cannot be used).

**`StartContainer` fails.** When the engine refused, its error wraps the
engine client's `*ExitError`, whose `Stderr` has the engine's message: an
image that cannot be pulled, a name already in use, an invalid run
option. A `*TransportError` with `Op` `"start"` means the engine client
itself is missing.

**Permission errors on a remote target.** File operations match
`fs.ErrPermission` when the tool that failed said `Permission denied` or
`Operation not permitted`. Checks the shell does itself are not
recognized: `ReadFile` or `RealPath` of a path below a directory the user
cannot search returns `fs.ErrNotExist` remotely, where the local machine
returns `fs.ErrPermission`. See [Files](files.md).

**`Wait` takes long after the program exited.** A background child holds
the program's output open; see
[Running commands](running-commands.md#cancellation).

**A canceled container program keeps running.** Cancellation signals the
program inside the container through a second `exec`. If the engine was
unreachable at that moment, only the local client was killed, and the
program lives on. Stop the container (or use `StartContainer`, whose
`Close` removes it).

### Seeing what runs

`WithLogger` logs, at debug level, every transport command line (ssh or
engine arguments), every program's arguments and the names of the
variables it sets, never their values:

```go
logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
h, err := hostexec.SSH("deploy@build.example.com", hostexec.WithLogger(logger))
```

Copy a logged ssh command line into a terminal to reproduce a connection
problem by hand; add `-v` to see ssh's own diagnosis.

The [ExitError and Cmd.Output examples](examples.md) show the local
errors with real output.
