---
title: Running and secrets
weight: 10
summary: "Start Claude Code from a rendered profile, how secrets reach it without the core seeing them, adopting running terminals and resuming sessions."
---

## Start

```go
cl := interactive.New(c, interactive.WithBinary("claude"))
s, err := cl.Start(ctx, interactive.Spec{
    Name:   "dev",
    Cwd:    workDir,
    Launch: bundle.Launch, // Profile.Render
    Prompt: "start with the failing test",
})
```

Start builds `claude <Launch.Args> --session-id <id> -- <Prompt>` (a
generated UUID unless `Spec.SessionID` is set; `Resume: true` uses
`--resume` and needs the ID), runs it with `Launch.Env` as the terminal's
environment, and tells the core never to type notes about the terminal into
its parent. The session ID is stored in the terminal label
`interactive.LabelSession`, so `Adopt` and `List` can recover it.

## Secrets

herdr-core persists a terminal's environment in plain text and shows it to
anyone who can connect. `Launch.SecretEnv` therefore never goes into the run
request. With secrets, Start:

1. creates a 0700 directory on the host (`WithHost`, default this machine) and
   writes a 0600 file in it;
2. starts the terminal with a shim in front of Claude Code, which reads the
   file, deletes it and the directory, and only then runs Claude Code;
3. deletes the file itself if the terminal fails to start.

The file's path is in the terminal's argv; its content is not. The shim fails
closed: if the file is missing, Claude Code does not start. `Launch.Unset`
names are removed with `env -u` (also without secrets).

The POSIX shim installs an `EXIT` trap that removes the file and directory
before it sources the file, so a file that fails to source does not stay
behind; it looks up `rm` with `command -p`. Names the shell treats specially
or refuses to assign (`PATH`, `IFS`, `ENV`, `PS1`, `PS2`, `PS4`, `PPID`, `UID`,
`EUID`, `SHELLOPTS`, `BASH_ENV`, and a few more) are rejected in `SecretEnv` with
`ErrInvalid`; pass such a variable in `Launch.Env` if it is not secret. A
binary whose path contains `=` is rejected too when env(1) is involved.

### Where the file lives, and what can remain

`WithSecretsDir(dir)` chooses the directory on the host. The default, for a
Client on this machine, is `$XDG_RUNTIME_DIR` (memory-backed and private to the
user on most systems) when it is set, else the temporary directory; for a host
given with `WithHost` it is that host's temporary directory. The core must see
the same directory: a core under `PrivateTmp`, in a container or running as
another user cannot read the file, and the shim then fails closed with a
"no such file" or "permission denied" error from `sh`; pass a directory both
can reach.

The file can remain on disk when the supervisor crashes between writing it and
starting the terminal, when the terminal is killed before `sh` reaches the
removal, or when `/bin/sh` does not exist. It is 0600 inside a 0700 directory,
so only the same user (and root) can read it, but it holds the secrets in plain
text for as long as it stays. `Client.SweepSecrets(ctx, olderThan)` removes the
`claude-launch-*` directories older than a given age (at least a minute); call
it at startup or periodically, with an age longer than any launch takes.

| Shim | Needs | How |
| ---- | ----- | --- |
| `ShimPOSIX()` (default) | `/bin/sh`, `env`, `rm` on the terminal's machine | the file holds `export NAME='value'` lines, sourced by `sh -c` |
| `ShimSelf(argv...)` | your application's binary on the terminal's machine | a JSON file read by `interactive.LaunchShim`, no shell parsing of values |

For the self shim, route the subcommand to `LaunchShim`; the arguments are
the file, `--` and the command:

```go
case "launch":
    // os.Args: <app> launch <file> -- claude ...
    log.Fatal(interactive.LaunchShim(os.Args[2], os.Args[4:]))
```

`WithHost` must be the machine the core runs on: for a core reached over SSH
or in a container, pass the matching `hostexec.Host`.

## Adopt and list

```go
s, err := cl.Adopt(ctx, "t7")                                  // by address or name
all, err := cl.List(ctx, map[string]string{"team": "backend"}) // live terminals with these labels
```

`Session.Transcript(configDir)` returns the path of the session's JSONL
transcript, built with `settings.ProjectKey` of the terminal's working
directory.
