# claude/interactive

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/claude/interactive.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/interactive)

Run, adopt, drive, stop, record and take over interactive Claude Code in
herdr-core terminals. It is the interactive twin of
[claude/headless](../headless/): the same launch parameters from
[claude/settings](../settings/), a terminal from [herdr/core](../../herdr/core/)
instead of a `claude -p` process.

- **Start or adopt** a session, with secrets delivered through a private file
  and a small shim instead of the core's plain-text environment.
- **Typed state** from Claude Code's own status reports: idle, working, done,
  blocked, background, finished.
- **Safe input**: messages are typed only when the state allows (`GateIdle`,
  `GateQueued`), with the check repeated by the core.
- **Stop** with interrupt, grace period and kill; **take over** and **hold the
  size** like a person attached.
- **Dialogs** classified with [claude/dialog](../dialog/), answered only for
  the entries you name.
- **Record** the terminal with [term/recording](../../term/recording/)
  (sequence numbers, gaps, asciicast export) and fan it out to live viewers.

## Install

```sh
go get github.com/aurimasniekis/go-x/claude/interactive@latest
```

## Usage

```go
c, err := core.Dial(ctx)
if err != nil {
    return err
}
cl := interactive.New(c)

bundle, err := profile.Render(layout) // claude/settings
if err != nil {
    return err
}
s, err := cl.Start(ctx, interactive.Spec{
    Name:   "dev",
    Cwd:    workDir,
    Launch: bundle.Launch, // SecretEnv goes through the shim, never the core
})
if err != nil {
    return err
}
if _, err := s.Wait(ctx, interactive.PhaseIdle); err != nil {
    return err
}
sent, err := s.Send(ctx, "run the tests and fix what fails", interactive.GateIdle)
if err != nil {
    return err
}
// Send returns before the turn starts, so wait for the turn after it.
st, err := s.WaitTurn(ctx, sent.Turn, interactive.PhaseIdle, interactive.PhaseBlocked)
```

Guides: [running and secrets](docs/running.md), [state, input and
stopping](docs/driving.md), [dialogs, recording and takeover](docs/watching.md).
Tests use the in-memory core of `herdr/core/coretest`.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
