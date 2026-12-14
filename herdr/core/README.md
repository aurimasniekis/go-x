# herdr/core

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/herdr/core.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/herdr/core)

Client for herdr-core (hc): terminals, attach streams, events, files, documents and machines over its JSON-RPC protocol.

[herdr-core](https://herdr.dev/core/) keeps programs such as coding
agents running in terminals that outlive their callers. This package
speaks its framed protocol: one connection carries JSON-RPC calls, raw
terminal streams and event subscriptions, with flow control. It also
writes and parses OSC 7501 status reports, writes `config.toml` and
templates, and runs isolated cores for tests. Standard library and the
sibling [hostexec](https://pkg.go.dev/github.com/aurimasniekis/go-x/hostexec) only.

## Install

```sh
go get github.com/aurimasniekis/go-x/herdr/core@latest
```

## Usage

Connect to this machine's core and run a program in a terminal:

```go
c, err := core.Dial(ctx) // resolves the socket as hc does
if err != nil {
    return err // core.ErrNotRunning: start one with hc server start
}
defer c.Close()

r, err := c.Run(ctx, core.RunRequest{
    Argv:   []string{"make", "test"},
    Cwd:    "/src/project",
    Labels: map[string]string{"role": "test"},
    Wait:   true, // block until it exits or checks in
})
if err != nil {
    return err
}
fmt.Println(r.Address, *r.Wait.ExitCode, r.Output)
```

Errors from the core are `*core.Error` values; branch on their kind with
`core.KindOf(err) == core.KindNotFound`. Methods the core does not offer
fail with `core.ErrUnsupported` before anything is sent.

### Agents in terminals

Start a long-running program, type into it, and read its screen:

```go
t, err := c.Run(ctx, core.RunRequest{Argv: []string{"claude"}, Name: "review"})
_, err = c.Send(ctx, core.SendRequest{Terminal: "review", Text: "Review src/x.go"})
w, err := c.Wait(ctx, core.WaitRequest{Terminal: "review"}) // next status report or exit
s, err := c.Read(ctx, core.ReadRequest{Terminal: "review", Lines: 40})
_, err = c.Interrupt(ctx, "review", 10*time.Second)
```

`Keys` presses named keys (`"enter"`, `"ctrl+c"`), `Put` drops a file into
a terminal's working directory, `Exec` runs a command to completion, and
`ReadFile`, `WriteFile` and `EditFile` work on any machine the core
reaches.

### Attach and events

`Attach` returns a `Stream`: an `io.ReadWriter` over the terminal's raw
output and input, with flow control. `Subscribe` follows changes as
events; a `View` keeps the current list of terminals:

```go
s, err := c.Attach(ctx, core.AttachRequest{Terminal: "review", Cols: 120, Rows: 40})
go io.Copy(s, os.Stdin)
io.Copy(os.Stdout, s) // until the terminal ends or s.Close
end, _ := s.End()

sub, err := c.Subscribe(ctx, core.SubscribeRequest{Labels: map[string]string{"role": "test"}})
view := core.NewView(sub.Snapshot())
for ev, err := range sub.All(ctx) {
    if err != nil {
        return err
    }
    view.Apply(ev)
}
```

A paint that replaces the whole screen is marked: `Chunk.Repaint` is set on
the first output of a stream and on the output after a resize notice. With
`ResizeNotifications` (for observers), herdr-core also announces the fresh
paint a reader more than 4 MiB behind gets instead of the backlog, so a
recorder knows where output was skipped:

```go
s, err := c.Attach(ctx, core.AttachRequest{Terminal: "review", Cols: 120, Rows: 40,
    Observe: true, ResizeNotifications: true})
for {
    ch, err := s.Next(ctx)
    if err != nil {
        break // io.EOF: see s.End()
    }
    if ch.Repaint {
        rec.Gap() // what follows replaces the screen
    }
    rec.Write(ch)
}
```

### Other hosts and machines

`DialCommand` runs `herdr-core connect` on any `hostexec.Host`: this
machine, an SSH host or a container. `hc connect` starts a core when none
is running; `WithNoAutostart` fails with `ErrNotRunning` instead:

```go
h, err := hostexec.SSH("deploy@build-1")
c, err := core.DialCommand(ctx, h, core.WithSession("ci"), core.WithNoAutostart())
```

A core can also add other machines and run terminals there (`On`).
`MachineVia` registers a hostexec target that the core reaches through
its `via` command:

```go
box, err := hostexec.Docker("sandbox")
req, err := core.MachineVia(box, "sandbox")
_, err = c.AddMachine(ctx, req)
_, err = c.Run(ctx, core.RunRequest{On: "sandbox", Argv: []string{"sh"}})
```

### Status reports

Programs tell herdr-core their state with OSC 7501 escape sequences:

```go
core.WriteReport(os.Stdout, core.Report{State: core.StatusWorking, App: "builder", Title: "Compiling"})
core.WriteReport(os.Stdout, core.Report{State: core.StatusBlocked, Kind: core.BlockedPermission, Message: "Deploy?"})
r, err := core.ParseReport(seq) // lenient: BEL or ST, unknown keys ignored
```

### Isolated cores

`Home` is a session with its own config, state and socket, for tests and
sandboxes; it refuses the `default` session. `CLI` runs the hc commands
that have no API method:

```go
home := core.Home{Dir: dir, Session: "sandbox"} // keep dir short: socket paths are limited
_ = home.Write(ctx, nil, core.Config{Shell: []string{"/bin/sh"}, Notes: new(false)})
_ = home.WriteTemplate(ctx, nil, core.Template{Name: "reviewer", Command: "claude", Body: "Review it."})

cli, _ := home.CLI(nil) // nil: this machine
_, err := cli.StartServer(ctx)
defer cli.StopServer(context.WithoutCancel(ctx))
c, err := home.Dial(ctx)
```

### Testing with coretest

`coretest` is an in-memory herdr-core for tests: a real `*core.Client` talks
to it over a pipe, and the test plays the programs in its terminals.

```go
import "github.com/aurimasniekis/go-x/herdr/core/coretest"

fake := coretest.New(t)
agent := fake.Add(core.Terminal{Name: "agent"})
fake.SetStatus(agent.Address, core.Status{State: core.StatusIdle})
fake.OnInput(func(in coretest.Input) { // each message is a turn
    if in.Send != nil {
        fake.SetStatus(in.Terminal, core.Status{State: core.StatusWorking})
        fake.SetStatus(in.Terminal, core.Status{State: core.StatusIdle})
    }
})
c := fake.Client(t.Context())
res, err := c.Send(t.Context(), core.SendRequest{Terminal: "agent", Text: "hi", Wait: true})
// res.Wait.Turn == 1, fake.Sent("agent")[0].Text == "hi"
```

## Limitations

| Area | Limitation |
| ---- | ---------- |
| Reconnect | None: when `Client.Done` is closed, dial again and take a fresh snapshot. Event sequence numbers restart with each core process. |
| Autostart | `DialCommand` without `WithNoAutostart` starts a core on the target when none is running. |
| Socket discovery | `Dial` and `DialSocket` are Unix-only; on Windows use `DialCommand`. The `config.toml` socket key is read with a minimal TOML reader: an unreadable file is ignored, as hc does. |
| Plaintext environment | `RunRequest.Env` is stored by the core in plaintext; pass secrets in `RunRequest.SecretEnv`, which is delivered through a 0600 file and never stored. |
| Experimental API | Methods and fields marked "Experimental:" (device networks, machine access, size control) follow unreleased herdr-core features and may change in any release. |
| Catch-up repaints | herdr-core marks a fresh repaint for a reader that fell behind only by the RESIZE it sends observers that asked for `ResizeNotifications`; for other viewers it arrives as plain output. |
| Interactive commands | `hc attach` and `hc machine login` need a person at a terminal; `CLI` does not run them. |

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
