# hostexec

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/hostexec.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/hostexec)

Run programs, write files and reach Unix sockets locally, over SSH or in
Docker and Podman containers, through the system binaries. One `Host` type
with the same methods everywhere, an `os/exec`-style `Cmd`, and environment
values that never appear on a command line. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/hostexec@latest
```

## Usage

A `Host` is where programs run. The zero `Host` is this machine:

```go
var h hostexec.Host

cmd := h.Command("claude", "-p", "--output-format", "stream-json")
cmd.Env = []string{"ANTHROPIC_API_KEY=" + key} // never on a command line
cmd.Dir = "/srv/project"
cmd.CancelSignal = syscall.SIGTERM // on ctx cancel; SIGKILL after WaitDelay
out, err := cmd.Output(ctx)

var ee *hostexec.ExitError
if errors.As(err, &ee) {
    log.Printf("exit %d: %s", ee.Code, ee.Stderr)
}
```

`Cmd` follows `os/exec`: `Run`, `Output`, `CombinedOutput`, `Start` and
`Wait`, `StdinPipe`, `StdoutPipe` and `StderrPipe`, plus `Signal`, which
reaches the program's whole process group.

### SSH

`SSH` drives the system `ssh` client, so `~/.ssh/config`, agents and keys
work as usual. Authentication is non-interactive (`BatchMode=yes`) and all
commands share one multiplexed connection, closed by `Close`:

```go
h, err := hostexec.SSH("deploy@build-1",
    hostexec.WithPort(2222),
    hostexec.WithIdentityFile(keyPath),
    hostexec.WithHostKeyPolicy(hostexec.HostKeyAcceptNew), // default: strict
    hostexec.WithEnv("LANG=C.UTF-8"),
)
if err != nil {
    return err
}
defer h.Close()

if err := h.Connect(ctx); errors.Is(err, hostexec.ErrAuth) { // optional: fail early
    return err
}
out, err := h.Command("uname", "-a").Output(ctx)
```

### Docker and Podman

`Docker` and `Podman` enter an existing container with `exec`;
`StartContainer` starts a throwaway one (`run -d --rm --init ... sleep
infinity`) that `Close` removes. `WithEngineHost` runs the engine client
on another Host, such as an SSH Host:

```go
h, err := hostexec.Docker("web", hostexec.WithUser("app"))

box, err := hostexec.StartContainer(ctx, hostexec.EnginePodman, "alpine:3",
    hostexec.WithVolume(src+":/src:ro"),
    hostexec.WithNetwork("none"),
)
defer box.Close() // removes the container

remote, err := hostexec.Docker("web", hostexec.WithEngineHost(sshHost))
```

### Files and sockets

File operations work on every Host with exact modes (the umask is not
applied). `WriteFS` copies an `fs.FS` into a new directory atomically:

```go
dir, err := h.MkdirTemp(ctx, "", "session-")
err = h.WriteFS(ctx, dir+"/config", fstest.MapFS{
    "settings.json":     {Data: settings, Mode: 0o644},
    ".credentials.json": {Data: creds, Mode: 0o600},
})
err = h.WriteFile(ctx, dir+"/prompt.txt", prompt, 0o600)
data, err := h.ReadFile(ctx, dir+"/out.json")
defer h.RemoveAll(ctx, dir)

conn, err := h.DialUnix(ctx, "/run/app.sock")         // local and SSH
conn, err = h.DialCommand(ctx, "socat", "-", "UNIX-CONNECT:/run/app.sock")
```

`Via` returns the shell command line that reaches the target (`ssh ... --
host`, `docker exec -i NAME /bin/sh -c`) for tools that take one.

### Target requirements

Remote targets need `/bin/sh` and the POSIX tools `dd` (to start
programs), `kill` (signals and cancellation), and `cat`, `chmod`,
`mkdir`, `mktemp`, `mv`, `readlink`, `rm`, `rmdir` and `wc` (file
operations), plus `tar` for `WriteFS`. BusyBox images such as Alpine
work. Programs start through a small, data-free bootstrap; arguments,
environment and directory travel on the transport's standard input.

## Limitations

| Area | Limitation |
| ---- | ---------- |
| Platforms | Runs programs on Unix only; elsewhere `Start` returns `errors.ErrUnsupported`. |
| SSH exit codes | `ssh` reports a remote death by signal as 255, the code it also uses for its own failures. Once the program has started, a lost connection is therefore an `*ExitError` with `Code` 255, not a `*TransportError`. |
| Remote permission errors | File operations match `fs.ErrPermission` when the failing tool says so (`Permission denied`, `Operation not permitted`). A path below a directory the user cannot search looks missing (`fs.ErrNotExist`) to `ReadFile` and `RealPath`. |
| SSH authentication | Non-interactive only (`BatchMode=yes`): keys, agents and certificates, no passwords or prompts. |
| SSH multiplexing | A failing shared connection is a `*TransportError`, not a silent fallback. Use `WithoutMultiplexing` for servers that refuse multiplexed sessions. |
| No terminal | No PTY is allocated. Programs that need one behave differently, and a dropped SSH connection does not send them SIGHUP. |
| Process groups | `Signal` and cancellation reach the program's process group. Children that start their own session (`setsid`, daemons) escape it. |
| Signal by PID | Remote signals go by PID through `kill`. If the program exits and the PID is reused before `Wait` notices, the signal can reach another process. |
| Container cancellation | Killing the `docker exec` client does not stop the program in the container, so cancellation signals the program's group inside the container first. If that fails (container gone, engine down), the program may keep running. |
| Container sockets | `DialUnix` returns `errors.ErrUnsupported` for containers; use `DialCommand` with a stdio bridge such as `socat`. |
| Container `Via` | `Via` returns `errors.ErrUnsupported` for the local machine and for containers whose engine runs on another Host. |
| Untested against real servers | The SSH path is tested against a fake `ssh` client. `ssh -W` (used by `DialUnix`) through a shared connection needs `AllowStreamLocalForwarding` on the server. |

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
