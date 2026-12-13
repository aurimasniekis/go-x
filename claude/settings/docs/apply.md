---
title: Writing the configuration
weight: 40
summary: "Write a rendered profile with Apply, on this machine or over SSH: real paths, what Apply owns and keeps, re-applying, cleanup and hardening."
---

`Render` does no I/O: it returns a `Bundle` whose `Config` (and `Project`)
is a `Tree` of files. `Apply` writes a tree into a directory through a
`hostexec.Host`, which is this machine (a nil Host), an SSH server or a
container. This guide covers the order of the steps, what `Apply` does to
files that are already there, and how to keep a session from changing the
next launch.

## Paths come first

Claude Code keys workspace trust and per-project state by **real** path:
on macOS `/tmp` is `/private/tmp` and `/var` is `/private/var`, and a
directory reached through a symbolic link has a different key than the one
Claude Code computes. So resolve directories on the target before
rendering:

1. Create the directories (`Host.MkdirAll` or `Host.MkdirTemp`).
2. Resolve them with `Host.RealPath`, and resolve trusted directories in a
   `State` with `State.ResolvePaths`.
3. Build the profile from the resolved paths and `Render` it.
4. `Apply` the config tree to `Layout.ConfigDir`, and the project tree
   (set whenever the layout has a `WorkDir`) to `Layout.WorkDir`.

`Render` rejects a `Layout` whose directories are not absolute, clean
slash paths (`ErrLayout`), and a `State` whose project keys are not
(`ErrPath`), but it cannot tell whether a path is real on the target.

## A complete run over SSH

```go
func prepare(ctx context.Context, host *hostexec.Host, repo, task string) (*settings.Bundle, error) {
    // One config directory per run, so parallel runs share no state.
    tmp, err := host.MkdirTemp(ctx, "", "claude-")
    if err != nil {
        return nil, err
    }
    cfg, err := host.RealPath(ctx, tmp)
    if err != nil {
        return nil, err
    }
    work, err := host.RealPath(ctx, repo)
    if err != nil {
        return nil, err // wraps fs.ErrNotExist for a missing repository
    }

    layout := settings.Layout{ConfigDir: cfg, WorkDir: work}
    protect, err := settings.ProtectRules(layout)
    if err != nil {
        return nil, err
    }
    p := settings.MergeProfiles(
        settings.Unattended([]string{work}),
        settings.Profile{
            Session: &settings.Settings{
                Model:       "opus",
                Permissions: &settings.Permissions{Deny: protect},
            },
            User: settings.Scope{ClaudeMD: "Task: " + task},
        },
    )
    b, err := p.Render(layout)
    if err != nil {
        return nil, err
    }
    if err := settings.Apply(ctx, host, cfg, b.Config, settings.StripKeys(settings.CommandKeys()...)); err != nil {
        return nil, err
    }
    return b, nil
}
```

The caller creates the host and closes it when the session is over:

```go
host, err := hostexec.SSH("agent@runner.example.com")
if err != nil {
    return err
}
defer host.Close()

b, err := prepare(ctx, host, "/srv/repos/payments", "Fix the flaky test in ledger_test.go")
```

For a container, use `hostexec.Docker(name)`, `hostexec.Podman(name)` or
`hostexec.StartContainer`; nothing else changes. Starting Claude Code with
`b.Launch` is covered in [Launching and secrets](launch.md).

## What Apply does to existing files

Each file in a tree has an `ApplyMode`, set by `Render`:

| Mode | Used for | What Apply does |
| ---- | -------- | --------------- |
| `ApplyReplace` | Markdown files, `launch/*`, `.mcp.json`, `Files` | writes the file whole, atomically, with its mode |
| `ApplyOwnKeys` | `settings.json`, `.claude/settings.json`, `.claude/settings.local.json` | sets the profile's top-level keys, removes keys an earlier Apply set that the profile dropped, keeps every other key |
| `ApplyMergeObject` | `.claude.json` | deep-merges the profile's state into the object already there |

Apply records what it owns in a manifest: `launch/manifest.json` in a
config directory, `.claude/launch/manifest.json` in a project. With it,
applying a changed profile converges:

- A file an earlier Apply wrote and the new tree lacks is removed, along
  with directories that become empty.
- A top-level settings key an earlier Apply set and the new profile lacks
  is removed from the file.
- Files and keys Apply never wrote are never touched: sessions, history,
  credentials and settings that Claude Code or a person wrote stay.

Two consequences to plan for:

- Owning a key means owning all of it. Keys are top-level, and their
  values are not merged: if the profile sets `permissions` in the user
  `settings.json`, the whole `permissions` object is the profile's on
  every Apply, and rules Claude Code or a person added there (an "always
  allow" answer, for example) are replaced. The same holds for `hooks`,
  `env`, `sandbox` and every other object, and for a project's
  `.claude/settings.json`, where the repository's own `permissions` are
  replaced by the profile's, not added to. When the profile drops the key,
  Apply removes it, and the repository's value does not come back.
  Settings to add to a repository's, rather than replace, belong in
  `Session`, which Claude Code never writes and layers over the project
  file.
- `.claude.json` is merged, never pruned. A trusted directory stays trusted
  after the profile drops it; edit the file yourself to revoke it.

The manifest is written before any change, naming both the old and the new
files, and narrowed afterwards, so an interrupted Apply (a cancelled
context, a lost SSH connection) never leaves a file that the next Apply
does not know it owns. Run the same Apply again to finish.

## Merging into a file Claude Code writes

`Apply` handles the files of a profile. To change a JSON file that Claude
Code writes itself and that no profile part generates (extra keys of
`.claude.json` in the launch's own config directory, say), use
`MergeFile`:

```go
err := settings.MergeFile(ctx, host, cfgDir, ".claude.json", map[string]any{
    "projects": map[string]any{workDir: map[string]any{"hasTrustDialogAccepted": true}},
})
```

Objects merge recursively, any other value replaces the existing one, and
every key you do not mention stays, unknown ones included. The file is
created when missing (mode 0600) and replaced atomically. `MergeFile`
neither reads nor changes the ownership manifest, so it never removes
files of an earlier `Apply` and can run before or after it. It also never
removes keys: for keys that must disappear when a later profile stops
setting them, put the file in the tree as `ApplyOwnKeys`.

**Removing keys an earlier launch set.** This is what `ApplyOwnKeys`
plus the manifest already do: `Apply` records the top-level keys it set,
and the next `Apply` deletes those the new tree no longer has, keeps
every other key, and strips planted ones with `StripKeys`. The manifest is
written before any change with the old and new keys together, so an
interrupted `Apply` loses nothing, and `ResetCorrupt` recovers from a
manifest that cannot be read. Nested keys of an `ApplyMergeObject` file
are not tracked: a merge only adds.

## Project trees

With a `WorkDir` in the `Layout`, `Render` always returns `b.Project`, the
tree for the work directory; apply it there:

```go
if err := settings.Apply(ctx, host, work, b.Project); err != nil {
    return err
}
```

`b.Project` is empty when the profile has no `Project`. Apply it anyway:
it uses the project's manifest, `.claude/launch/manifest.json`, so a
profile that drops its `Project` removes every file and settings key the
last one wrote, and the manifest with them. Into a work directory that no
profile wrote to, an empty tree writes nothing. Without a `WorkDir`,
`b.Project` is nil and there is nothing to apply.

`Apply` refuses a nil tree with an error wrapping `ErrInvalid`: a tree
knows which manifest it uses, a nil one does not, and the config tree's
manifest path in a work directory would leave the project files behind.

Project files overwrite what the repository tracks. `ClaudeMD` becomes
`CLAUDE.md` at the project root and `MCP` becomes `.mcp.json`, both
written whole: a repository's own `CLAUDE.md` or `.mcp.json` is replaced,
shows up as modified in `git status`, and is deleted once a later profile
drops the field. The same goes for `Files`, rules, agents, commands and
skills at a path the repository already has. In a checked-out repository,
prefer the user scope and `Profile.MCP`, or a work directory that is not
someone's checkout. `.claude/settings.json` and
`.claude/settings.local.json` are owned-keys files: their other keys stay,
but each top-level key the profile sets replaces the repository's value of
that key whole (see below).

## Hardening against the session

A session can edit files with its tools. If the config directory outlives
the session, what it changes there applies to the next launch. Three
measures, in order of strength:

1. **A fresh directory per run** (`Host.MkdirTemp`, as above) leaves nothing
   for the next launch to inherit. Use it for untrusted work. Note that
   Apply never removes files it did not write, so on a reused directory a
   session that added `agents/x.md` or a skill keeps it.
2. **`StripKeys(CommandKeys()...)`** removes keys that run commands, add
   environment or credentials, or widen permissions (`hooks`, `env`,
   `permissions`, `statusLine`, `apiKeyHelper`, `sandbox`, `enabledPlugins`
   and more) from every `ApplyOwnKeys` file, unless the profile sets them
   itself. A hook planted in `settings.json` between launches is gone
   before the next one starts. Stripped key names are logged at warning
   level when you pass `WithLogger`.
3. **`ProtectRules(layout)`** returns deny rules for the Edit and Write
   tools covering `launch/`, `settings.json` and `.claude.json` in the
   config directory and the project's `.claude/settings*.json` and
   `.claude/launch/`. Add them to `Session` or user permissions. They do not
   cover shell commands: pair them with the sandbox or Bash deny rules when
   that matters. A directory holding a glob character (`*?[]{}\!`) cannot be
   matched literally, and `ProtectRules` returns an error wrapping `ErrPath`.

## Errors

| Error | Cause | What to do |
| ----- | ----- | ---------- |
| `ErrPath` | `dir` is not an absolute clean path, or a path inside it resolves outside it through a symbolic link | fix the path; never follow a link out of the directory |
| `ErrNotObject` | an existing `settings.json` or `.claude.json` is not a JSON object | inspect the file; Apply will not merge into it |
| `ErrManifest` | the manifest cannot be read | pass `ResetCorrupt()` to set it aside and start over |
| `ErrInvalid` | the tree is nil | apply `b.Config` or `b.Project`, or an empty tree from `NewTree(nil)` for a config directory |
| `*hostexec.TransportError` | the connection to the host (ssh, container engine) failed or broke | wrapped; `errors.As` finds it. It does not match `*hostexec.ExitError` and never matches `fs.ErrNotExist`: retry or fix the connection |
| other hostexec errors | a file operation failed on the host | wrapped; `errors.Is(err, fs.ErrPermission)`, `fs.ErrNotExist` and friends work; a failed command is a `*hostexec.ExitError` |
| `ctx.Err()` | the context ended | wrapped; Apply checks it between files, so run it again |

`ResetCorrupt` copies the manifest to `launch/manifest.json.corrupt` and
each owned-keys settings file of the tree to `<file>.corrupt`, then starts
those settings files afresh, since nobody can tell which of their keys an
earlier Apply set. Files the old manifest named are no longer known and
stay.

`Apply` checks every directory with `RealPath` before writing into it. A
link swapped in between that check and the write is not detected, and
Apply must not run concurrently on the same directory.

## Without Apply

A `Tree` implements `fs.FS`, `fs.ReadFileFS`, `fs.ReadDirFS` and
`fs.StatFS`, with file modes, so other tools take it directly when the
target directory is new and no merging is needed:

- `host.WriteFS(ctx, dir, b.Config)` assembles the directory next to `dir`
  and renames it into place; `dir` must not exist yet.
- `os.CopyFS(dir, b.Config)` writes it locally.
- `tar.Writer.AddFS(b.Config)` streams it into a container image.
- `claude/headless` takes it with `WithConfigFS(b.Config, dir)`.

These write `.claude.json` whole instead of merging, and keep no manifest,
so a later `Apply` to the same directory treats every file as not its own.
