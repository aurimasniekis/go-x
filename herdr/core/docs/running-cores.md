---
title: Running and configuring a core
weight: 70
summary: "Start, stop, update and inspect cores with CLI and the server methods, run isolated cores with Home, and write config.toml and templates."
---

Most programs connect to a core someone else runs. This guide is for
the ones that run cores themselves: test suites, sandboxes, CI jobs and
tools that set up a machine.

## The hc commands: CLI

Starting a core and updating hc have no API method (there is no core to
call yet, or the call would replace it), so `CLI` runs the `hc`
commands instead, on any `hostexec.Host`:

```go
cli := core.CLI{} // the zero CLI: herdr-core from this machine's PATH

st, err := cli.StartServer(ctx)
if err != nil {
    return err
}
fmt.Println("core", st.Version, "pid", st.PID, "live terminals", st.Live)
```

| Method | Runs | Notes |
| ------ | ---- | ----- |
| `StartServer` | `hc server start` | Starts the session's core with the command's environment if it is not running, and returns its `ServerStatus`. On macOS hc starts it as a one-shot launchd job; it keeps running after the command. |
| `StopServer` | `hc server stop` | Stops the core and waits for it to exit; reports whether one was running. Never starts one. |
| `Update` | `hc update` | Installs a release (`Version`: at least this one; `From`: a binary on the host; `Force`: allow older or another generation) and restarts the running core onto it. `From` with `Version` is `ErrInvalid`. |
| `UpdateMachine` | `hc machine update NAME` | Updates hc on an added machine and reconnects it. |
| `Version` | `hc --version` | The installed version, such as `0.1.23`. |

`CLI` fields: `Host` (nil means this machine), `Path` (the program;
empty means the lookup `DialCommand` uses), `Session` (sets
`HC_SESSION`), `Env` (extra `NAME=value` entries) and `Unset`
(variables to remove). A CLI is a plain value, safe for concurrent use
when its Host is.

Failures hc reports as JSON become a `*core.Error` whose `Method` is the
command line; a missing hc wraps `hostexec.ErrNotFound`; output that is
not what hc should print wraps `ErrProtocol`. The interactive commands
(`hc attach`, `hc machine login`) need a person at a terminal and are
not offered.

The core the environment of `StartServer` gives it is the environment
of every terminal it starts. Start it from an environment you would be
happy for those programs to inherit, and remember that terminals'
`RunRequest.Env` is stored in plaintext; pass secrets in
`RunRequest.SecretEnv`, see [terminals](terminals.md).

## Server methods on a Client

A connected Client manages the core it is connected to:

| Method | Does |
| ------ | ---- |
| `ServerStatus` | Identity, version, pid, uptime, holders, live and finished counts, and how hc was installed. |
| `StopServer` | Stops the core and its programs. Kept terminals stay pending and get new shells when the core next starts. The connection ends. |
| `RestartServer(env)` | A planned restart (after an update): screens are saved, programs keep running and the next core adopts them. The connection ends. |
| `Templates` | The templates the core can run by name. |
| `Discover` | The core's whole API as an OpenRPC document. |

`RestartServer` with a non-nil `env` replaces the next core's
environment; it must contain `PATH` (`ErrInvalid` otherwise) and needs
the core's `restart_environment` feature (`ErrUnsupported` otherwise).
nil keeps the current environment. After either stop or restart, dial
again.

## Isolated cores: Home

`Home` is a session whose config, state and socket all live under one
directory, apart from the user's own cores. It is what tests and
sandboxes should use: nothing they do can touch the user's terminals.

```go
dir, err := os.MkdirTemp("/tmp", "hc") // short: see below
if err != nil {
    return err
}
defer os.RemoveAll(dir)

home := core.Home{Dir: dir, Session: "itest"}
if err := home.Write(ctx, nil, core.Config{Shell: []string{"/bin/sh"}, Notes: new(false)}); err != nil {
    return err
}
cli, err := home.CLI(nil) // nil: this machine
if err != nil {
    return err
}
if _, err := cli.StartServer(ctx); err != nil {
    return err
}
defer cli.StopServer(context.WithoutCancel(ctx)) // stop it even if ctx ended

c, err := home.Dial(ctx)
if err != nil {
    return err
}
defer c.Close()
```

Rules and details:

- `Dir` must be absolute. Under it the Home uses `config/`
  (`XDG_CONFIG_HOME`), `state/` (`XDG_STATE_HOME`) and `run/`
  (`XDG_RUNTIME_DIR`); the socket is `run/herdr-core/SESSION.sock`
  unless `Socket` is set.
- `Session` must be named and **must not be `default`**, so a Home
  never reaches the user's own core. Both are checked: `ErrInvalid`.
- **Keep `Dir` short.** Unix socket paths are limited to about 100
  bytes (103 on macOS and the BSDs, 107 on Linux); `t.TempDir()` or
  macOS's per-user `TMPDIR` often leaves too little, and `Paths`,
  `Env`, `CLI`, `Write`, `WriteTemplate` and `Dial` then fail with
  `ErrSocketPath`. A directory directly under `/tmp` works.
- `Paths` returns the files (`Config`, `Templates`, `State`, `Socket`);
  `Env` the variables that point hc at the Home (`XDG_CONFIG_HOME`,
  `XDG_STATE_HOME`, `XDG_RUNTIME_DIR`, `HC_SESSION`, `HC_SOCKET`);
  `Unset` the variables to remove: `HC_TERMINAL_ID`,
  `HC_TERMINAL_SOCKET`, `HC_SESSION`, `HC_SOCKET` and every other
  `HC_*` variable inherited from this process, so a core started for the
  Home never picks up the operator's own session. `Home.CLI` applies
  both. A Home refuses the `default` session with `ErrInvalid`.
- `Write` writes `config.toml` with mode 0600 in directories made with
  0700; `WriteTemplate` writes `templates/NAME.md` beside it.

A Home works on other machines too: pass the Host to `Write`,
`WriteTemplate` and `CLI`, and connect with `DialCommand`, pointing
`herdr-core connect` at the Home through the CLI's environment:

```go
h, err := hostexec.SSH("ci@build.example.com")
if err != nil {
    return err
}
defer h.Close()

home := core.Home{Dir: "/tmp/hc-ci", Session: "ci"}
if err := home.Write(ctx, h, core.Config{}); err != nil {
    return err
}
cli, err := home.CLI(h)
if err != nil {
    return err
}
if _, err := cli.StartServer(ctx); err != nil {
    return err
}
c, err := core.DialCommand(ctx, h, core.WithConnectEnv(cli.Env...), core.WithNoAutostart())
```

`Paths`, `Env` and `Dial` take no Host: they describe a Home on this
machine and check its socket path against this machine's limit. With a
remote Host, `CLI`, `Write` and `WriteTemplate` leave that check to the
target, whose operating system decides the limit: hc there checks the
path when it starts the core, so a path too long for the target fails
`StartServer`, not `CLI`. Take the variables for `DialCommand` from
`cli.Env`, as above, rather than `Home.Env`.

## config.toml: Config

`Config` renders herdr-core's `config.toml`. Zero fields are left out
so hc's defaults apply; pointer fields are the settings whose zero value
is a setting of its own (`Notes: new(false)` turns notes off, a zero
`DraftWait` disables the draft wait).

| Field | Key | Default |
| ----- | --- | ------- |
| `Shell` | `shell` | the machine's shell |
| `DetachKey` | `detach_key` | `ctrl+\` |
| `WaitTimeout` | `wait_timeout` | 180s |
| `Notes` | `notes` | on |
| `NotesQuiet` | `notes_quiet` | 3s |
| `DraftWait` | `draft_wait` | 60s |
| `Headless` | `headless` | 200x120 |
| `HistoryMB` | `history_mb` | 5 |
| `RestoreScreen` | `restore_screen` | off |
| `Socket` | `socket` | resolved as in [connecting](connecting.md); `HC_SOCKET` wins |
| `MachineTimeout` | `machine_timeout` | 30s |
| `CloudURL` | `cloud_url` | the hosted control plane |

`MarshalText` fails with `ErrInvalid` for a `Shell` without a program,
a negative duration, a `Headless` size outside 1 to 65535, a negative
or non-finite `HistoryMB`, or a string that is not UTF-8. Write the
result with `Home.Write`, or yourself to
`$XDG_CONFIG_HOME/herdr-core/config.toml`. A core reads its settings
when it starts, and some again on each use; restart it after changing
the config to be sure they apply.

## Templates

A template is `templates/NAME.md` beside `config.toml`: front matter
saying how to start an agent, and a body that becomes its first
message. Running the template's name with a task starts it (see
[terminals](terminals.md)); `hc run NAME "task"` does the same.

```go
t := core.Template{
    Name:        "reviewer",
    Description: "Read-only code review",
    Command:     "claude --permission-mode plan",
    Body:        "Review the change you are given. Report problems; do not edit files.",
}
if err := home.WriteTemplate(ctx, nil, t); err != nil {
    return err
}
```

- `Command` is a shell command line and is required.
- The first message goes in once the agent reports its first status.
  For agents that do not report (see [status reports](status-reports.md)),
  set `ReadyWhenQuiet` to wait for their output to settle instead.
- `Submit`, `Stop` and `PasteGapMS` override the keys that submit a
  message and stop the agent, and the pause between a paste and its
  submit.
- `Name` must pass `ValidTemplateName` (not empty, no `/`, not starting
  with `.`) for `WriteTemplate`; hc ignores the name in the front
  matter and uses the file name.

`MarshalText` fails with `ErrInvalid` without a command or for a front
matter value with a line break or surrounding blanks. `ParseTemplate`
reads a file as hc does and fails with `ErrInvalid` when the front
matter is missing or unclosed, a line is not `key: value`,
`paste_gap_ms` is not a number, or there is no command.

To start Claude Code sessions with settings built by `claude/settings`,
as terminals or templates, see [Using herdr/core with
claude/settings](/docs/herdr-core-with-claude-settings.md).
