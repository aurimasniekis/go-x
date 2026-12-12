---
title: Building a profile
weight: 10
summary: "What goes where in a Profile: settings scopes, permissions, model, environment, layering with MergeProfiles and the Unattended preset."
---

A `Profile` describes one launch of Claude Code as plain data. You build it
as a struct literal, layer it with `MergeProfiles`, and `Render` turns it
into files and launch parameters. This guide covers the settings half: where
each setting should live, how permissions and environment work, and how
profiles combine. Agents, skills and hooks are in
[Instructions, agents, skills and hooks](content.md); MCP servers in
[MCP servers](mcp.md).

## The parts of a profile

| Field | Becomes | Passed with |
| ----- | ------- | ----------- |
| `User` (`Scope`) | `settings.json`, `CLAUDE.md`, `agents/`, `skills/`, ... in the config directory | `CLAUDE_CONFIG_DIR` |
| `Project` (`*ProjectScope`) | `CLAUDE.md`, `.mcp.json` and `.claude/...` in the work directory | the working directory |
| `Session` (`*Settings`) | `launch/settings.json` | `--settings` |
| `MCP`, `StrictMCP` | `launch/mcp.json` | `--mcp-config`, `--strict-mcp-config` |
| `SettingSources`, `NoFileSettings` | nothing | `--setting-sources` |
| `SystemPrompt`, `ReplaceSystemPrompt` | `launch/system-prompt.md` | `--append-system-prompt-file` or `--system-prompt-file` |
| `AddDirs`, `PluginDirs` | nothing | `--add-dir`, `--plugin-dir` |
| `State` | merged into `.claude.json` | `CLAUDE_CONFIG_DIR` |
| `Auth` | nothing | `Launch.SecretEnv` only |
| `SecretEnv` | nothing | `Launch.SecretEnv` only |
| `Env` | nothing | `Launch.Env` |

`Render` needs a `Layout`: `ConfigDir` (required) and `WorkDir` (required
when the profile has a `Project`). With a `WorkDir`, the bundle always
holds a project tree, empty without a `Project`, so applying it cleans up
after a profile that had one. Both are absolute, clean slash paths on
the machine Claude Code runs on, so you can render on one machine for
another. See [Writing the configuration](apply.md) for why they must be
real paths.

## Choosing a settings scope

A profile can put the same `Settings` value in four places. Claude Code
reads all of them and layers them, so the choice is about precedence,
persistence and who else writes the file:

- **`Session`** becomes `launch/settings.json`, passed with `--settings`. It
  ranks above user, project and local settings, and Claude Code reads it but
  never writes it. This is the right default for anything a launch decides:
  model, permissions, hooks. Claude Code refuses some keys there, such as
  `prependPlugins` and the managed-only keys.
- **`User.Settings`** becomes `settings.json` in the config directory.
  Claude Code writes that file too (when the user changes `/config`, for
  example), so `Apply` sets only the profile's top-level keys and keeps the
  rest. Use it for settings that must persist into sessions started without
  your `--settings` flag, such as a later `claude --resume` by hand.
- **`Project.Settings`** becomes `<work>/.claude/settings.json`, usually a
  file checked into the repository; **`Project.LocalSettings`** becomes
  `.claude/settings.local.json`, the uncommitted one. Both are written with
  owned keys like the user file, so each key the profile sets replaces the
  repository's value of it whole: a `Permissions` here replaces the
  project's own rules instead of adding to them. To add rules to a
  repository's, use `Session`. See
  [Writing the configuration](apply.md#project-trees).

Claude Code ignores some keys outside user, managed and `--settings` scope,
so a repository cannot grant them to itself. Put these in `Session` or
`User.Settings`; `Render` reports them in `Project.Settings` and
`Project.LocalSettings` as `ErrInvalid`:

- `Permissions.DenyInsteadOfPrompting` and `Settings.AutoMode`;
- `Permissions.DefaultMode` set to `ModeAuto` or `ModeBypassPermissions`.

`SkipDangerousModePermissionPrompt` is read from user, local and managed
scope only, so it belongs in `User.Settings` or `Project.LocalSettings`,
not in `Session`; `Render` reports it in `Project.Settings`.
`Settings.Validate` checks one document and does not know its scope, so it
reports none of these.

To keep the files already on the target out of a launch, limit the scopes
Claude Code loads. `SettingSources` passes `--setting-sources` with the
scopes you list; `NoFileSettings` passes an empty list, so no user, project
or local settings file loads and only `Session` applies. Setting both is an
`ErrConflict`.

These flags limit settings files and MCP servers, not everything in the
config directory: plugins installed there still load with
`--setting-sources ""` and `--strict-mcp-config` (checked against Claude
Code 2.1.346). For a run that sees nothing from earlier sessions, render
and apply the profile to a new, empty `ConfigDir`, such as one from
`Host.MkdirTemp` (see [Writing the configuration](apply.md)), and add the
flags on top. A print-mode run shaped like that looks like this:

```go
p := settings.Profile{
    Session: &settings.Settings{
        DisableAllHooks: new(true),
        Permissions:     &settings.Permissions{DefaultMode: settings.ModeDontAsk},
    },
    NoFileSettings:      true,
    MCP:                 mcp,  // these servers...
    StrictMCP:           true, // ...and none from settings or .mcp.json
    SystemPrompt:        "You are the planner.",
    ReplaceSystemPrompt: true,
    Auth:                settings.Auth{APIKey: apiKey},
}
```

## Settings

`Settings` has typed fields for the keys this package validates or merges.
Every other key goes in `Extra` as raw JSON and is written unchanged:

```go
s := &settings.Settings{
    Model:         "opus",
    EffortLevel:   "high",                      // low, medium, high or xhigh
    FallbackModel: []string{"sonnet", "haiku"}, // at most three
    OutputStyle:   "terse",                     // an OutputStyle by name
    TUI:           "default",                   // the classic renderer
    Extra: map[string]json.RawMessage{
        "language": json.RawMessage(`"german"`),
    },
}
```

- Pointer fields (`*bool`, `*int`) are keys whose `false` or zero must be
  written explicitly. Write them with `new(true)`, `new(false)` or
  `new(30)`.
- An `Extra` key that duplicates a typed field is an `ErrConflict`; a key
  Claude Code does not document is an `ErrUnknownKey`. Render with
  `AllowUnknown()` to accept keys newer than this package; see
  [Validation and errors](validation.md#keys-newer-than-this-package).
- Output is JSON with sorted keys, byte for byte the same for the same
  input, so rendered trees diff cleanly.

### Permissions

A `PermissionRule` is a tool name, optionally followed by a specifier in
parentheses: `"Read"`, `"Bash(go test *)"`, `"mcp__github__get_issue"`.
Claude Code concatenates the rule lists of every scope and checks deny
first, then ask, then allow:

```go
s.Permissions = &settings.Permissions{
    Allow: []settings.PermissionRule{"Bash(go test *)", "Bash(git diff *)", "mcp__tracker__*"},
    Ask:   []settings.PermissionRule{"Bash(git push *)"},
    Deny:  []settings.PermissionRule{"Read(//etc/**)", "Read(~/.ssh/**)", "WebFetch"},

    DefaultMode:                          settings.ModeAcceptEdits,
    BlockWritesOutsideWorkingDirectories: new(true),
}
```

Things the validator catches, because Claude Code would skip the rule
silently:

- a rule that does not end at its closing parenthesis (`"Bash(git push"`);
- a tool-name glob in an allow rule anywhere but after `mcp__<server>__`
  (`"mcp__*"` and `"Bash*"` are rejected, `"mcp__tracker__*"` is fine);
- an `mcp__` rule with a specifier, which settings files ignore.

Read and Edit specifiers use gitignore syntax, and the leading slashes
matter: `//srv/x` is the absolute path `/srv/x`, `~/x` is under the home
directory, `/x` is relative to the settings file's root and `x` or `./x` to
the working directory. Prefer `//` paths in generated rules: they mean the
same thing in every scope. `NewPermissionRule("Read", "//srv/secrets/**")`
builds one, and `ParsePermissionRule` checks a rule that came from
elsewhere and returns an error wrapping `ErrRuleSyntax`.

The modes are `ModeDefault` (prompt for anything not allowed),
`ModeAcceptEdits`, `ModePlan`, `ModeAuto` (a classifier decides),
`ModeDontAsk` (deny anything that would prompt) and
`ModeBypassPermissions`. For a session nobody watches, `ModeDontAsk` or
`DenyInsteadOfPrompting` keeps it from waiting forever on a prompt.

### Sandbox and auto mode

`Settings.Sandbox` configures OS-level isolation of Bash commands, and
`Settings.AutoMode` adds prose rules for the auto mode classifier. Both are
typed so that their lists merge across profiles:

```go
s.Sandbox = &settings.Sandbox{
    Enabled:                  new(true),
    AutoAllowBashIfSandboxed: new(true),
    Filesystem:               &settings.SandboxFilesystem{AllowWrite: []string{"/srv/work"}},
    Network:                  &settings.SandboxNetwork{AllowedDomains: []string{"proxy.golang.org"}},
}
s.AutoMode = &settings.AutoMode{
    // Keep the built-in rules: a list without AutoModeDefaults replaces them.
    Environment: []string{settings.AutoModeDefaults, "The repository at /srv/work is ours."},
}
```

## Environment: four places, four purposes

| Where | Written to | Use for |
| ----- | ---------- | ------- |
| `Settings.Env` | the settings file | variables the session and its tools need, kept with the settings |
| `Profile.Env` | nowhere; `Launch.Env` | process variables such as `DISABLE_AUTOUPDATER` or `LANG` |
| `Auth` | nowhere; `Launch.SecretEnv` | the credential |
| `Profile.SecretEnv` | nowhere; `Launch.SecretEnv` | other secrets, such as tokens MCP servers reference as `${NAME}` |

`Launch.Env` is meant to be logged and persisted (a terminal runtime may
store it), and settings files are files. Neither may hold a secret.
`Render` rejects the credential variables (`ANTHROPIC_API_KEY`,
`ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`, `CLAUDE_CODE_OAUTH_TOKEN`)
and `CLAUDE_CONFIG_DIR`, which it sets from the layout, in `Profile.Env`
and `Profile.SecretEnv`, and a name set in both with an `ErrConflict`.
Validation reports the same credential variables in `Settings.Env`, in
every scope, since a settings file is persisted and its `env` overrides
the process environment, which would redirect or replace the `Auth`
credential. Other secrets in `Settings.Env` it cannot recognize; keep them
out. [Launching and secrets](launch.md) covers how other secrets reach the
process.

## Layering profiles

`MergeProfiles(base, overlays...)` layers profiles in order, which suits a
shared base with per-team and per-run overlays:

```go
p := settings.MergeProfiles(
    settings.Unattended([]string{workDir}),
    teamProfile,
    settings.Profile{
        Session: &settings.Settings{Model: "opus"},
        User:    settings.Scope{ClaudeMD: "Task: " + task},
        AddDirs: []string{cacheDir},
    },
)
```

The rules, per field:

- `Settings` (all four scopes) merge with `MergeSettings`: a set scalar
  wins, lists concatenate without duplicates, `Env` merges per key, hooks
  merge per matcher, `Extra` objects merge recursively.
- MCP servers, agents, skills, commands, output styles, rules and `Files`
  are replaced whole by name or path.
- `ClaudeMD` and `SystemPrompt` are joined with a blank line.
- `AddDirs` and `PluginDirs` concatenate without duplicates.
- `StrictMCP`, `NoFileSettings` and `ReplaceSystemPrompt` are true if any
  profile sets them.
- A non-nil `SettingSources` and a non-zero `Auth` replace earlier ones.
- `Env` and `SecretEnv` merge per key; `State` merges like JSON objects.

Merging never removes anything: an overlay cannot drop a deny rule or turn
`StrictMCP` back off. When you need that, merge and then edit the result,
which shares no memory with the inputs (except values inside `Frontmatter`
maps).

## Unattended sessions

`Unattended(trusted)` is the base profile for a session nobody watches:

- `permissions.denyInsteadOfPrompting`, so a tool call that would wait on a
  permission prompt is denied instead (Claude Code 2.1.319 and later);
- `tui: "default"`, the classic renderer, which keeps a terminal's
  scrollback readable for whoever looks later;
- `UnattendedState(trusted...)` merged into `.claude.json`: onboarding done,
  a theme chosen, the language server recommendation off, the auto mode
  environment setup prompt dismissed and each trusted directory trusted, so
  no first-run dialog blocks the session;
- `DISABLE_AUTOUPDATER=1` and `DISABLE_UPDATES=1`, so the installed version
  stays put.

The settings go to `Session` by default. Pass `InUserSettings()` to put them
in the user `settings.json` instead, for interactive sessions that a person
may later resume without your flags:

```go
base := settings.Unattended([]string{workDir, memoryDir}, settings.InUserSettings())
```

Two options add to the profile:

- `DenyTerminalPrompts()` denies `AskUserQuestion` and `EnterPlanMode`, the
  tools that ask a person at the terminal;
  `denyInsteadOfPrompting` covers permission prompts only. Name a tool to
  keep it, as in `DenyTerminalPrompts("EnterPlanMode")`.
- `CodeMode()` sets `CLAUDE_CODE_EXPERIMENTAL_CODE_MODE=1` and records both
  Code Mode caveats as accepted, so the opt-in dialog does not stop the
  session. A profile that sets the variable itself gets the same state at
  `Render` without the option.

```go
base := settings.Unattended(dirs, settings.DenyTerminalPrompts(), settings.CodeMode())
```

Claude Code keeps transcripts and auto memory under
`projects/<key>` in the config directory. `ProjectKey(path)` returns that
key (every character that is not an ASCII letter or digit becomes `-`), and
`ProjectRoot(ctx, host, dir)` walks up from `dir` to the first `.git` and
returns that directory, or the main checkout when it is a linked git
worktree, so the key matches what a session in a subdirectory uses. It
returns read errors other than a missing `.git`, such as a transport
failure, instead of guessing. Both rely on observed, undocumented behaviour.

`StatusLine.Wrap(wrapper...)` returns a copy whose command runs the wrapper
with the original command as its last argument, to keep a profile's status
line under a launcher. `Hooks.Add` already skips a hook equal to one in the
group, so adding the same hook twice is safe.

Print-mode (`-p`) runs skip the trust dialog anyway; the state does no harm
there. The trusted directories must be real absolute paths on the target;
`State.ResolvePaths` resolves them, see [Writing the configuration](apply.md).
The state relies on undocumented keys, covered in
[Validation and errors](validation.md#experimental-keys).
