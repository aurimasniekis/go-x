# claude/settings

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/claude/settings.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/settings)

Generate Claude Code configuration (settings, MCP servers, memory, system
prompts, agents, skills, commands, output styles and the global state file)
and the flags and environment to launch Claude Code with it. Typed,
validated, deterministic, and lossless for keys it does not know. Files are
written through [`hostexec`](https://pkg.go.dev/github.com/aurimasniekis/go-x/hostexec), so the target can be this
machine, an SSH server or a container. Standard library plus `hostexec`.

Verified against Claude Code 2.1.346.

## Install

```sh
go get github.com/aurimasniekis/go-x/claude/settings@latest
```

## Usage

Describe a launch as a `Profile`, render it, write the files, then start
Claude Code with the launch parameters:

```go
p := settings.MergeProfiles(
    settings.Unattended([]string{workDir}), // no prompts, no dialogs, no updates
    settings.Profile{
        Session: &settings.Settings{
            Model: "opus",
            Permissions: &settings.Permissions{
                Allow: []settings.PermissionRule{"Bash(go test *)"},
                Deny:  []settings.PermissionRule{"Read(//etc/**)"},
            },
        },
        User: settings.Scope{
            ClaudeMD: "Run the tests before you finish.",
            Agents:   []settings.Agent{{Name: "reviewer", Description: "Reviews diffs", Prompt: "..."}},
            Skills:   []settings.Skill{{Name: "deploy", Description: "Deploys", Body: "..."}},
        },
        MCP: settings.MCPConfig{Servers: map[string]settings.MCPServer{
            "tracker": {Command: "tracker-mcp", Env: map[string]string{"TOKEN": "${TRACKER_TOKEN}"}},
        }},
        StrictMCP: true,
        SecretEnv: settings.Secrets{"TRACKER_TOKEN": trackerToken}, // for ${TRACKER_TOKEN}
        Auth:      settings.Auth{OAuthToken: token}, // only ever in SecretEnv
    },
)

b, err := p.Render(settings.Layout{ConfigDir: cfgDir, WorkDir: workDir})
if err != nil {
    for _, problem := range settings.Problems(err) {
        log.Printf("%s: %v", problem.Path, problem.Err)
    }
    return err
}

// host is a *hostexec.Host; nil means this machine.
if err := settings.Apply(ctx, host, cfgDir, b.Config); err != nil {
    return err
}

cmd := b.Launch.Command(host, "claude", "-p", "--output-format", "stream-json", "--", prompt)
cmd.Dir = workDir
out, err := cmd.Output(ctx)
```

Directories must be real absolute paths on the target, because Claude Code
keys workspace trust by real path (`/tmp` is `/private/tmp` on macOS):
resolve them with `host.RealPath`, or `State.ResolvePaths` for trusted
directories.

`Render` writes `settings.json` (user scope, owned keys only),
`.claude.json` (merged), `CLAUDE.md`, `agents/`, `skills/`, `commands/`,
`output-styles/`, `rules/` and `launch/{settings.json,mcp.json,system-prompt.md}`
in the config directory, and `CLAUDE.md`, `.mcp.json` and `.claude/` in the
project. `Launch.Args` holds only configuration flags; append run flags,
then `--` and the prompt.

`Apply` keeps what Claude Code writes itself. It sets only its own keys in
`settings.json`, merges into `.claude.json`, and records what it owns in
`launch/manifest.json`, so a later profile that drops an agent or a
setting removes it and nothing else. An owned key is owned whole: a
profile that sets `permissions` replaces the entire `permissions` object,
including rules Claude Code added. Project files overwrite the
repository's: a project `ClaudeMD` or `MCP` replaces a tracked `CLAUDE.md`
or `.mcp.json`, and dropping it later deletes the file. With a `WorkDir`,
apply `b.Project` to it too, even for a profile without a `Project`, so
that what an earlier one wrote there is removed. Add `settings.StripKeys(settings.CommandKeys()...)`
to remove command-running keys a session may have planted, and
`settings.ProtectRules(layout)` to deny the file tools edits to the next
launch's configuration.

Documents also work on their own:

```go
s, err := settings.ParseSettings(data)   // unknown keys are kept
err = s.Validate()                       // what Claude Code would reject or skip
merged := settings.MergeSettings(base, s) // Claude Code's layering rules
out, err := json.Marshal(merged)          // sorted, deterministic

h := settings.Hooks{}
h.Add(settings.HookPostToolUse, "Edit|Write",
    settings.Hook{Type: settings.HookCommand, Command: "make lint FILE=" + settings.ShellQuote(file)})
```

Merge keys into another file Claude Code writes with
`settings.MergeFile(ctx, host, dir, ".claude.json", patch)`, and make a
launch gateway-only with `Auth{GatewayOnly: true, BaseURL: ..., AuthToken: ...}`:
Render then refuses any other credential, credential helper, provider or
proxy variable in the profile (`ErrGateway`). See the guides in `docs/`.

## Limitations

| Area | Limitation |
| ---- | ---------- |
| Undocumented keys | `.claude.json` keys (`hasCompletedOnboarding`, `lspRecommendationDisabled`, the Code Mode flags) are typed but marked Experimental: observed in Claude Code 2.1.346, not documented. |
| Markdown | Agents, skills and commands are written, not parsed: frontmatter is YAML in its JSON-compatible form. |
| Strictness | Unknown settings keys and hook events are validation errors. To accept newer ones, render with `settings.AllowUnknown()` (they become `Bundle.Warnings`), or filter a standalone `Validate` with `Problems` and `errors.Is`. |
| Windows | Targets are POSIX: slash paths and POSIX shell quoting. |
| Containment | `Apply` checks every directory with `RealPath` before using it. A link swapped in between that check and the write is not detected. |

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
