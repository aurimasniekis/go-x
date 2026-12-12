---
title: Using herdr/core with claude/settings
weight: 6
summary: "Start Claude Code sessions in herdr-core terminals with settings built by claude/settings."
---

`herdr/core` runs programs in herdr-core terminals. `claude/settings`
builds what one Claude Code session needs: its config files and a
`Launch` with its arguments and environment. Neither module imports the
other (herdr-core is agent-neutral, and Claude Code also runs without a
terminal runtime, see `claude/headless`). Both take a `hostexec.Host`
for the machine the session runs on, so the glue is a few lines.

## The glue

Render the profile for paths on that machine, write the config there,
then start `claude` in a terminal with the launch arguments and the
non-secret environment:

```go
b, err := profile.Render(settings.Layout{ConfigDir: cfg, WorkDir: repo})
if err != nil {
    return err
}
// Apply writes atomically, keeps file modes and prunes files it wrote before.
if err := settings.Apply(ctx, host, cfg, b.Config); err != nil {
    return err
}

c, err := core.DialCommand(ctx, host, core.WithNoAutostart())
if err != nil {
    return err
}
defer c.Close()

t, err := c.Run(ctx, core.RunRequest{
    Argv:     append([]string{"claude"}, b.Launch.Args...),
    Env:      b.Launch.Env, // never b.Launch.SecretEnv: see below
    Cwd:      repo,
    Name:     "review",
    NoParent: true,
    Labels:   map[string]string{"role": "review"},
})
```

When the layout has a `WorkDir`, also apply `b.Project` to the work
directory. It is empty when the profile has no `Project`, which removes
what an earlier profile's `Project` wrote there.

Claude Code prints OSC 7501 status reports itself, so herdr-core knows
when it is working, done or blocked: `Wait`, `Send` and the `status`
event work without anything else.

## Things to get right

- **No secrets in `Env`.** herdr-core stores a terminal's environment
  in plaintext, so `Launch.SecretEnv` must not go into `RunRequest.Env`.
  Deliver credentials another way: for example an `apiKeyHelper` in the
  settings, or a small launcher script that reads a 0600 file and then
  runs `claude`.
- **Unset variables yourself.** `RunRequest.Env` can only add or
  override variables. If `Launch.Unset` matters (for example when the
  core itself runs inside Claude Code), prefix the command with
  `env -u NAME ...`.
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
