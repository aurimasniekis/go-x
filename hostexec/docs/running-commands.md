---
title: Running commands
weight: 20
summary: "Cmd in depth: arguments and PATH lookup, environment and secrets, working directory, input and output, Run versus Output, cancellation with CancelSignal and WaitDelay, and process groups."
---

`Host.Command` returns a `*Cmd`, modeled on `os/exec.Cmd`: set its fields,
then call `Run`, `Output`, `CombinedOutput`, or `Start` and `Wait`. The same
`Cmd` works on every target. This page covers each field and what happens
when the context ends. Streaming through pipes is in
[Streaming and long-running processes](streaming.md).

A complete call, with every field that usually matters:

```go
cmd := h.Command("deploy-tool", "--project", project)
cmd.Env = []string{"API_TOKEN=" + token} // never on a command line
cmd.Unset = []string{"HISTFILE"}
cmd.Dir = "/srv/app"
cmd.CancelSignal = syscall.SIGTERM // on ctx done; the default is SIGKILL
cmd.WaitDelay = 30 * time.Second   // then SIGKILL
cmd.Stderr = os.Stderr

out, err := cmd.Output(ctx)
if ee, ok := errors.AsType[*hostexec.ExitError](err); ok {
    return fmt.Errorf("deploy-tool exited %d", ee.Code)
}
if err != nil {
    return err // could not start, transport failure or ctx ended
}
```

## Program and arguments

`Command(name, arg...)` sets `Args`. There is no shell: each argument
reaches the program exactly as given, whatever characters it contains,
on every target. `name` is looked up in the target's `PATH` unless it
contains a slash, using the environment the program will get (so
`WithEnv("PATH=...")` or `Cmd.Env` changes the lookup); relative `PATH`
entries are ignored. A missing program makes `Start` fail with an error
wrapping `ErrNotFound`.

When you want shell features (pipes, globs, `&&`), run a shell and pass
values as positional parameters instead of formatting them into the
script, so they are never parsed as shell code:

```go
cmd := h.Command("sh", "-c", `grep -c -- "$1" "$2"`, "sh", pattern, logFile)
```

`Start` rejects, with an error wrapping `fs.ErrInvalid`, an empty `Args`,
a program name starting with `-` and any argument containing a NUL byte.

Arguments are visible to every user of the target through `ps` and
`/proc`. Never put secrets in them.

`Cmd.String` returns the arguments quoted for a POSIX shell, for logs. It
never includes the environment.

## Environment

The program inherits the environment of where it runs: this process's on
the local machine, the SSH session's on a server, the container's in a
container. On top of that, in order:

1. Names in `WithUnset` and `Cmd.Unset` are removed.
2. `WithEnv` entries of the Host are added.
3. `Cmd.Env` entries are added. A later entry wins over an earlier one
   with the same name, so `Cmd.Env` overrides `WithEnv`.

A name that is both unset and set ends up set. Names must match
`[A-Za-z_][A-Za-z0-9_]*` and must not start with `_hx_`, which the remote
bootstrap reserves; entries need an `=` and values must not contain NUL.
Anything else fails `Start` with `fs.ErrInvalid`. `Unset` takes exact names,
not patterns.

### Secrets

Environment values never appear on a command line, on this machine or on
the target, for any backend:

- Locally they go straight to `execve` through `os/exec`.
- Over SSH and into containers the remote command is a fixed bootstrap that
  carries no data. The arguments, environment and directory follow on the
  ssh or `docker exec` client's standard input, ahead of the program's own
  input. The engine client's arguments contain only the container name and
  the bootstrap.
- `WithLogger` logs variable names, never values.

So `Cmd.Env` (or `WithEnv` for every program of a Host) is the place for
API keys and tokens. Keep in mind what the environment does not protect
against: the program itself, processes of the same user and root on the
target can read it (`/proc/PID/environ`), and the program passes it on to
its children. Use `Unset` to keep inherited secrets from programs that do
not need them.

## Working directory

`Cmd.Dir`, else the Host's `WithDir`, else the backend's default: this
process's directory locally, the login directory (usually home) over SSH,
the image's working directory in a container. It must be an absolute path
on the target (`fs.ErrInvalid` otherwise). On remote targets `Start`
changes into it before running the program, so a missing directory is an
error from `Start`, a `*fs.PathError` with `Op` `"chdir"` wrapping
`fs.ErrNotExist`, the same as locally; a directory you may not enter wraps
`fs.ErrPermission`.

## Input and output

| Field | Nil means | Otherwise |
| ----- | --------- | --------- |
| `Stdin` | empty input | an `*os.File` is passed directly on the local machine; any other reader is copied by a goroutine once the program has started |
| `Stdout`, `Stderr` | discarded | written as the program produces output |

Details that matter in practice:

- If `Start` fails, `Stdin` is not read and the writers are never called.
- `Wait` does not wait for the `Stdin` copy to finish; a program that exits
  without reading all its input simply stops the copy.
- If `Stdout` and `Stderr` are the same writer, at most one `Write` runs at
  a time, so a plain `bytes.Buffer` is safe there.
- No `Write` happens after `Wait` returns.
- Remote output passes through this process. A writer that blocks stalls
  the program on the target once the transport's buffers fill.

The convenience methods set the writers for you:

| Method | Returns | Requires |
| ------ | ------- | -------- |
| `Run(ctx)` | error | nothing |
| `Output(ctx)` | stdout and error | `Stdout` unset |
| `CombinedOutput(ctx)` | stdout and stderr interleaved, and error | `Stdout` and `Stderr` unset |

`Output` also keeps the last 64 KiB of standard error in
`ExitError.Stderr` when `Stderr` is unset, which is usually all you need
for an error message. If you set `Stderr` yourself, `ExitError.Stderr` is
nil. Output collected before a failure is still returned.

## Cancellation

The context passed to `Start` (or `Run`, `Output`, `CombinedOutput`)
bounds the program's whole lifetime, as with `exec.CommandContext`. A
context that is already done makes `Start` fail at once. When it ends
while the program runs:

1. `CancelSignal` (default `os.Kill`, SIGKILL) goes to the program's
   process group on the target.
2. If the program has not exited `WaitDelay` later (default
   `DefaultWaitDelay`, 10s), the local process is killed: the program
   itself, or the ssh or engine client for remote targets.
3. `Wait` returns an error that wraps the context's error, so
   `errors.Is(err, context.DeadlineExceeded)` works. If the program also
   exited unsuccessfully, the error wraps its `*ExitError` too.

Give programs that can clean up a chance to do it:

```go
ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
defer cancel()

cmd := h.Command("make", "test")
cmd.CancelSignal = syscall.SIGTERM
cmd.WaitDelay = 15 * time.Second
err := cmd.Run(ctx)
if errors.Is(err, context.DeadlineExceeded) {
    return fmt.Errorf("tests timed out: %w", err)
}
```

`CancelSignal` must be one of SIGHUP, SIGINT, SIGQUIT, SIGKILL, SIGUSR1,
SIGUSR2 or SIGTERM, the signals every backend can deliver; any other makes
`Start` fail with `errors.ErrUnsupported`. A negative `WaitDelay` means no
limit: the Host waits for the program however long it takes.

On remote targets the signal is sent by running `kill` on the target, so it
needs a working connection. If that fails (the server is unreachable, the
container is gone), killing the local client after `WaitDelay` is all that
is left. Over SSH that closes the session, which programs usually notice
when they next read input or write output. In a container it does not stop
the program at all: `docker exec` and `podman exec` do not forward the
client's death, so the program may keep running.

`WaitDelay` also bounds how long `Wait` waits for output after the program
exits. A background child that inherited standard output keeps it open:

```go
// Locally, Output returns after WaitDelay, not after 100s: the pipes are
// closed once the shell has exited and WaitDelay has passed.
out, err := h.Command("sh", "-c", "sleep 100 & echo started").Output(ctx)
```

Over SSH it is worse: the server keeps the session open while any process
holds its output, so the ssh client, and with it the program as far as
`Wait` can tell, runs for the full 100 seconds. Redirect the output of
background children (`sleep 100 >/dev/null 2>&1 &`) to avoid both.

## Process groups

Every program leads a process group where the target allows it: locally
each program gets its own group, and on SSH targets the session's process
is a group leader. `Cmd.Signal` and cancellation signal the whole group, so
a shell script's children receive the signal too. Where the program leads
no group (common with `docker exec`), the signal goes to the program alone.

Children that start their own session (`setsid`, daemons that double-fork)
leave the group and are not signaled. No terminal is allocated, so a
dropped SSH connection does not send SIGHUP: a program that ignores its
input and output can outlive the connection.

## Reuse and concurrency

A `Cmd` runs once; build a new one for every run. Use it from one
goroutine, except that `Signal` may be called while another goroutine is in
`Wait`. The `Host` is safe for concurrent use, so run many commands at once
by creating one `Cmd` per goroutine.

Errors from all of this are summarized in
[Errors and troubleshooting](errors.md); runnable versions of the snippets
are on the [Examples](examples.md) page.
