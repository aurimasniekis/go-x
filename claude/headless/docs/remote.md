---
title: Running claude remotely
weight: 40
summary: "Run claude over SSH or in Docker and Podman containers through hostexec: hosts, binaries, working directories, environment and secrets, and uploaded configuration and workspaces."
---

`WithHost` runs claude on a [hostexec](https://pkg.go.dev/github.com/aurimasniekis/go-x/hostexec)
`Host`: this machine (the default), a server over SSH, or a Docker or
Podman container. Everything else stays the same: the message stream,
control requests and callbacks travel over the remote process's standard
input and output, so permission handlers, hooks and SDK MCP servers run
in your process while claude runs elsewhere.

## Choosing a host

```go
// A server, through the system's ssh client and its configuration.
h, err := hostexec.SSH("agent@build.example.com", hostexec.WithPort(2222))

// An existing container.
h, err := hostexec.Docker("claude-runner")
h, err := hostexec.Podman("claude-runner")

// A throwaway container, removed by h.Close.
h, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, "registry.example.com/claude-runner:latest",
    hostexec.WithVolume("/srv/checkouts/api:/work"),
)
```

Then pass it to the client, once for every call or per call:

```go
defer h.Close()

client := headless.New(
    headless.WithHost(h),
    headless.WithDir("/work"),
)
res, err := client.Run(ctx, "Run the tests and explain the failures")
```

A Host is safe for concurrent use, and an SSH Host shares one connection
between all its commands, so one Host can serve many parallel runs.
`hostexec.SSH` does not connect until the first command; call
`h.Connect(ctx)` first if you want connection errors up front.

## The claude binary and working directory

`WithBinary` names the program: a name looked up in the target's `PATH`,
or a path on the target. The default is `claude`. Non-interactive SSH
sessions often have a shorter `PATH` than a login shell, so an absolute
path is the reliable choice:

```go
headless.WithBinary("/home/agent/.local/bin/claude")
```

When the binary is missing, `Run`, `Query`, `Start` and `Version` return
an error matching `ErrNotFound` (also when the remote shell reports exit
status 127).

`WithDir` sets the working directory, an absolute path on the target.
Without it claude starts in the Host's default directory: this process's
directory locally, the login directory over SSH, the image's working
directory in a container.

## Environment and secrets

`WithEnv` sets a variable for claude on top of what it inherits on the
target. Values never appear on a command line: hostexec sends them on the
transport's standard input, so other users of the server cannot see them
in `ps`, and this package never logs them. That makes the environment the
place for credentials:

```go
client := headless.New(
    headless.WithHost(h),
    headless.WithAPIKey(apiKey),       // ANTHROPIC_API_KEY
    // or headless.WithOAuthToken(token), from "claude setup-token"
    headless.WithEnv("GITHUB_TOKEN", ghToken),
    headless.WithoutEnv("AWS_PROFILE"), // remove an inherited variable
)
```

Two defaults apply everywhere: `DISABLE_AUTOUPDATER=1` is set, so that
runs do not update the CLI under you, and `CLAUDECODE` is removed, so a
claude started from inside Claude Code does not refuse to run as nested.
`WithoutEnv("DISABLE_AUTOUPDATER")` and `WithEnv("CLAUDECODE", ...)` undo
them.

`WithoutEnv` removes inherited variables only; a value set with
`WithEnv` (or `WithAPIKey`, `WithOAuthToken`, `WithConfigDir`) always
reaches claude, whatever the option order. To replace a variable the
server has with your own, name it in both:

```go
headless.WithoutEnv("ANTHROPIC_API_KEY"), // remove whatever the server has
headless.WithAPIKey(apiKey),              // ours applies, in either order
```

Arguments, unlike the environment, are visible on the target. Keep
secrets out of `WithArgs`, `WithSettings` JSON and `WithMCPServers` (an
MCP server's `Env` and `Headers` end up in a `--mcp-config` argument).
`Client.Command` returns the environment too, so do not log a `Command`'s
`Env`.

## Uploading configuration and files

A remote claude needs its configuration and usually a workspace.
`WithConfigFS` and `WithFiles` copy an `fs.FS` from this process to the
target before claude starts, atomically, keeping file modes. Any
`fs.FS` works: `os.DirFS`, `fstest.MapFS`, or files embedded in your
program:

```go
//go:embed agent-config
var configFiles embed.FS
```

```go
config, err := fs.Sub(configFiles, "agent-config") // settings.json, CLAUDE.md, agents/, skills/
if err != nil {
    return err
}
res, err := client.Run(ctx, "Review the change",
    headless.WithConfigFS(config, ""),           // CLAUDE_CONFIG_DIR points here
    headless.WithFiles("", os.DirFS("./change")), // claude runs in it
    headless.WithSettingSources(headless.SourceUser),
)
```

- **Targets.** A target is an absolute path on the target that must not
  exist yet (its parent must). An empty target means a new temporary
  directory, removed when claude exits. A non-empty target is left in
  place.
- **Working directory.** claude runs in the first `WithFiles` upload
  with an empty target, unless `WithDir` says otherwise.
- **Configuration.** `WithConfigFS` sets `CLAUDE_CONFIG_DIR` to the
  upload. It conflicts with `WithConfigDir` (and any other
  `CLAUDE_CONFIG_DIR`); using both is `ErrInvalidOption`. Only the last
  `WithConfigFS` counts.
- **Setting sources.** Settings in the uploaded directory are user
  settings. `WithSettingSources(headless.SourceUser)` loads only those,
  so the workspace's `.claude/settings.json` and
  `.claude/settings.local.json` are not loaded. Setting sources select
  settings files only: plugins installed in the configuration directory
  load whatever the sources, which is why a fresh `WithConfigFS` upload,
  not `WithSettingSources()`, is what keeps the target's own
  configuration out of a run.
- **What can be copied.** Regular files and directories only: a symbolic
  link in the file system fails the upload before anything is written.
- **Errors.** Upload errors are returned by `Run`, `Query` and `Start`;
  whatever was created is removed again. `Client.Command` returns
  `ErrNoTarget` for an upload with an empty target, because the
  temporary directory exists only once claude starts.

Uploads work on every Host, including this machine, which makes them a
convenient way to give a local run an isolated configuration too.

### Keeping sessions

Claude stores sessions in its configuration directory. A temporary
configuration is removed when claude exits, and with it the session. To
resume later, upload to a fixed path once and point later runs at it:

```go
cfgDir := "/srv/agents/run-42/claude" // must not exist yet

first, err := client.Run(ctx, "Plan the migration",
    headless.WithConfigFS(config, cfgDir),
)
// ... later, on the same host:
next, err := client.Run(ctx, "Do step one",
    headless.WithConfigDir(cfgDir),
    headless.WithResume(first.SessionID),
)
```

Remove the directory with `h.RemoveAll` when you are done with it. See
[Resuming and forking](resume.md).

## Stopping remote runs

Shutdown works the same as locally: an interrupt request, the end of
input, then SIGTERM and SIGKILL to claude's **process group on the
target**, so tools claude started (a test run, a dev server) stop too.
Over SSH, a process killed by a signal reports exit status 255, the same
code ssh uses for a lost connection; `ExitError.Signal` is only known for
local processes.

When the transport fails (ssh cannot connect or authenticate, the
container is gone), the error wraps a `*hostexec.TransportError`, and
`hostexec.ErrAuth` and `hostexec.ErrHostKey` identify the common SSH
causes. A transport failure is never an `*ExitError`, which is only for
claude itself exiting (a connection that drops while claude runs shows
up as `ExitError` with code 255):

```go
_, err := client.Run(ctx, prompt)
if te, ok := errors.AsType[*hostexec.TransportError](err); ok {
    return fmt.Errorf("cannot reach %s: %w", te.Host, err)
}
```

## Starting claude yourself

`Client.Command` returns the exact program, arguments, environment and
directory, for when something else must start the process, such as a
terminal multiplexer. The process must then get stream-json on its
standard input, starting with the initialize request, which is what
`Start` normally does for you.

## See also

- [Using a claude/settings profile](settings-profiles.md) to generate the
  configuration you upload.
- [Examples](examples.md): `WithHost`, `WithHost (docker)`, `WithFiles`.
- [hostexec](https://pkg.go.dev/github.com/aurimasniekis/go-x/hostexec)
  for Host options: ports, identity files, users, networks and volumes.
- [upload.go](../upload.go) and [options.go](../options.go).
