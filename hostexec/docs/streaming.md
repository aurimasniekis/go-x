---
title: Streaming and long-running processes
weight: 30
summary: "Talk to a running program through stdin and stdout pipes, read its output as it arrives, signal it, and stop it gracefully without deadlocks."
---

`Run` and `Output` suit programs that take input up front and finish.
Servers, agents and anything that speaks a protocol over standard input and
output need `Start`, pipes and `Wait`. Everything here works the same
locally, over SSH and in containers.

## Pipes

`StdinPipe`, `StdoutPipe` and `StderrPipe` return the caller's end of a
pipe to the program. The rules follow `os/exec`:

- Call them before `Start`, with the matching field (`Stdin`, `Stdout`,
  `Stderr`) unset, and at most once each. Otherwise they return an error.
- `Wait` closes them after the program exits. Read standard output (and
  standard error, if piped) to EOF before calling `Wait`, or you may lose
  the end of it.
- Closing the stdin pipe sends EOF to the program. `Wait` closes it too.
- Writes to the stdin pipe made before `Start` block until the program
  runs.
- `Output` and `CombinedOutput` cannot be combined with an output pipe.

On SSH and container targets the program's output starts with its own
first byte. Anything the login shell or the transport prints before the
program starts (a message of the day, `echo` in `.bashrc`) is removed from
standard output and kept out of standard error, so binary and
line-oriented protocols work without filtering. See
[Errors and troubleshooting](errors.md) for where that text goes.

## A line protocol over stdio

A request and response loop with a program that reads JSON lines on
standard input and writes them on standard output:

```go
cmd := h.Command("agent-server", "--stdio")
stdin, err := cmd.StdinPipe()
if err != nil {
    return err
}
stdout, err := cmd.StdoutPipe()
if err != nil {
    return err
}
cmd.Stderr = logWriter // or StderrPipe, drained by its own goroutine

if err := cmd.Start(ctx); err != nil {
    return err
}

lines := make(chan []byte)
go func() {
    defer close(lines)
    sc := bufio.NewScanner(stdout)
    sc.Buffer(make([]byte, 0, 64<<10), 16<<20) // allow long lines
    for sc.Scan() {
        lines <- bytes.Clone(sc.Bytes())
    }
}()

if _, err := fmt.Fprintln(stdin, `{"id":1,"method":"ping"}`); err != nil {
    return err
}
reply := <-lines
fmt.Printf("%s\n", reply)

_ = stdin.Close() // EOF: the server finishes
for range lines {
    // drain the rest, until EOF
}
return cmd.Wait()
```

Two habits prevent deadlocks:

- Always drain every output you piped, in its own goroutine, while you
  write input. A program blocked writing to a full stdout pipe stops
  reading its stdin, and your write then blocks too.
- If you do not need standard error as a stream, set `cmd.Stderr` to a
  writer (a log, a `bytes.Buffer`) instead of piping it. Nil discards it.

When the protocol is a byte stream rather than discrete runs of a program,
`Host.DialCommand` gives you the same program as a `net.Conn`, with
deadlines and half-close: see [Unix sockets and stdio bridges](sockets.md).

## Writing output as it arrives

`Stdout` and `Stderr` may be any `io.Writer`; writes happen as the program
produces output, in the order it wrote each stream. A writer that tags
lines, for logs:

```go
type prefixWriter struct {
    prefix string
    w      io.Writer
    buf    []byte
}

func (p *prefixWriter) Write(b []byte) (int, error) {
    p.buf = append(p.buf, b...)
    for {
        i := bytes.IndexByte(p.buf, '\n')
        if i < 0 {
            return len(b), nil
        }
        if _, err := fmt.Fprintf(p.w, "%s%s\n", p.prefix, p.buf[:i]); err != nil {
            return 0, err
        }
        p.buf = p.buf[i+1:]
    }
}

cmd := h.Command("make", "build")
cmd.Stdout = &prefixWriter{prefix: "[build] ", w: os.Stdout}
cmd.Stderr = &prefixWriter{prefix: "[build!] ", w: os.Stderr}
err := cmd.Run(ctx)
```

If `Stdout` and `Stderr` are the same writer, its `Write` is never called
concurrently. A slow writer slows the program: once buffers fill, the
program blocks writing its output, on the target too.

## Signals

`Cmd.Signal(ctx, sig)` sends a signal to the running program's process
group (or to the program alone where it leads no group). It supports
SIGHUP, SIGINT, SIGQUIT, SIGKILL, SIGUSR1, SIGUSR2 and SIGTERM; any other
returns `errors.ErrUnsupported`. After the program has exited it returns
`os.ErrProcessDone`.

Locally it is a `kill(2)` system call. On remote targets it runs `kill` on
the target, over the Host's connection, bounded by `ctx`; it can fail with
a transport error when the target is unreachable. Signals go by PID: if
the program has exited and its PID was reused before `Wait` noticed, the
signal can reach an unrelated process. The window is small, but do not
signal programs you have already seen exit.

`Signal` is the one method that may be called while another goroutine is
in `Wait`. That makes a graceful stop straightforward:

```go
// stop asks the program to exit, and kills it if it has not within grace.
func stop(ctx context.Context, cmd *hostexec.Cmd, grace time.Duration) error {
    done := make(chan error, 1)
    go func() { done <- cmd.Wait() }()

    err := cmd.Signal(ctx, syscall.SIGTERM)
    if err != nil && !errors.Is(err, os.ErrProcessDone) {
        return err
    }
    timer := time.NewTimer(grace)
    defer timer.Stop()
    select {
    case err := <-done:
        return err
    case <-timer.C:
        _ = cmd.Signal(ctx, syscall.SIGKILL)
        return <-done
    }
}
```

`Wait` closes the output pipes once the program has exited, so readers
still running get an error instead of EOF; treat that as the end of the
stream during shutdown.

If the stop is tied to a context anyway, let the `Cmd` do it:
`CancelSignal` and `WaitDelay` implement the same sequence when the
context passed to `Start` ends. See
[Running commands](running-commands.md#cancellation).

## Long-running programs over SSH

A program over SSH lives as long as its session. Things to plan for:

- `Host.Close` closes the shared connection, and with it every program
  still running over it. Close the Host after the programs.
- Keepalives (`WithKeepAlive`, default every 15s, 4 misses) make ssh notice
  a dead network in about a minute. `Wait` then returns an `*ExitError`
  with `Code` 255, ssh's own exit status, which looks the same as the
  program dying of a signal; see
  [Errors and troubleshooting](errors.md#exiterror).
- No terminal is allocated, so the program gets no SIGHUP when the
  connection drops. It finds out when it next reads its input (EOF) or
  writes its output (SIGPIPE or EPIPE). A program that does neither keeps
  running on the server.
- For programs that must survive the client, start them detached on the
  server under a service manager (`systemd-run`, a container) and talk to
  them over a socket instead, see [Unix sockets and stdio bridges](sockets.md).

Runnable versions of the pipe and signal patterns are on the
[Examples](examples.md) page.
