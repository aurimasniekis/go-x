---
title: Using herdr/core with claude/settings
weight: 6
summary: "Start Claude Code sessions in herdr-core terminals with settings built by claude/settings."
---

`herdr/core` runs programs in herdr-core terminals; `claude/settings`
builds what one Claude Code session needs: its arguments, its
environment and the files it reads. Neither module imports the other.
herdr-core is agent-neutral, and Claude Code also runs without a
terminal runtime (see `claude/headless`). Both sides use plain data
instead: arguments as `[]string`, environment as `map[string]string`,
and files as a path, a mode and bytes. The glue is a few lines in your
program.

## The glue

Write the files on the machine where the terminal runs, then start
`claude` with the arguments and environment. Here `launch` stands for
the value `claude/settings` builds (see its documentation for the exact
API), and `host` is the `hostexec.Host` of that machine:

```go
for _, f := range launch.Files {
    // hostexec writes atomically and keeps the mode: credentials stay 0600.
    if err := host.WriteFile(ctx, f.Path, f.Data, f.Mode); err != nil {
        return err
    }
}

c, err := core.DialCommand(ctx, host, core.WithNoAutostart())
if err != nil {
    return err
}
defer c.Close()

t, err := c.Run(ctx, core.RunRequest{
    Argv:     append([]string{"claude"}, launch.Args...),
    Env:      launch.Env,
    Cwd:      repo,
    Name:     "review",
    NoParent: true,
    Labels:   map[string]string{"role": "review"},
})
```

Claude Code prints OSC 7501 status reports itself, so herdr-core knows
when it is working, done or blocked: `Wait`, `Send` and the `status`
event work without anything else.

## Things to get right

- **No secrets in `Env`.** herdr-core stores a terminal's environment
  in plaintext. Put credentials in files with mode 0600, and pass only
  their paths.
- **Files go where the terminal runs.** For a terminal on a machine the
  core added (`RunRequest.On`), write through a `hostexec.Host` for that
  machine. `Client.WriteFile` reaches it too, but cannot set the mode of
  a new file.
- **One session per directory.** Point each session at its own config
  directory, so parallel sessions do not share state.
- **Templates for repeated roles.** A `core.Template` with
  `Command: "claude ..."` and the instructions as its body lets anyone
  start the role by name (`hc run reviewer "task"`); write it with
  `Home.WriteTemplate` or into the templates folder beside
  `config.toml`.
