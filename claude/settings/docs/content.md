---
title: Instructions, agents, skills and hooks
weight: 20
summary: "CLAUDE.md, rules, system prompts, subagents, skills with scripts, slash commands, output styles, hooks and the status line."
---

Besides settings, a `Scope` carries the Markdown files Claude Code loads
from a config directory or a project's `.claude` directory. Each type
renders to one file with YAML frontmatter, and `Render` validates all of
them together. This guide shows each one and the rules it is checked
against.

## Where the files go

| Scope field | User scope (config directory) | Project scope (work directory) |
| ----------- | ----------------------------- | ------------------------------ |
| `ClaudeMD` | `CLAUDE.md` | `CLAUDE.md` at the project root |
| `Rules` | `rules/<name>.md` | `.claude/rules/<name>.md` |
| `Agents` | `agents/<name>.md` | `.claude/agents/<name>.md` |
| `Commands` | `commands/<name>.md` | `.claude/commands/<name>.md` |
| `Skills` | `skills/<name>/SKILL.md` and its files | `.claude/skills/<name>/...` |
| `OutputStyles` | `output-styles/<name>.md` | `.claude/output-styles/<name>.md` |
| `Files` | any path in the directory | any path under `.claude/` |

Every one of these files is written whole (`ApplyReplace`) and recorded as
owned, so the next `Apply` removes it once the profile drops it. In a
project that is checked into git this includes a `CLAUDE.md` the repository
already tracks: a project `ClaudeMD` overwrites it, and dropping it later
deletes the file. Use a user-scope `ClaudeMD` or a rule when the repository
has its own.

Names must be unique per kind (`ErrConflict` at, for example,
`user.agents[1].name`), and no two definitions may produce the same file.

## Instructions: CLAUDE.md, rules and the system prompt

There are three ways to give Claude instructions, loaded at different
times:

```go
p := settings.Profile{
    User: settings.Scope{
        // Loaded into every session that uses this config directory.
        ClaudeMD: "Run the tests before you finish.\nNever push.",
        Rules: []settings.RuleFile{
            // Without Paths: always loaded, like CLAUDE.md.
            {Name: "style", Body: "Use American spelling in comments."},
            // With Paths: loaded only while Claude works on matching files.
            {Name: "go/errors", Paths: []string{"**/*.go"}, Body: "Wrap errors with %w."},
        },
    },
    // Part of the system prompt of this launch only.
    SystemPrompt: "You are reviewing pull request 1234.",
}
```

- A rule `Name` may contain `/` for a subdirectory, and must not end in
  `.md`.
- `SystemPrompt` is appended to Claude Code's default system prompt. Set
  `ReplaceSystemPrompt` to replace the default instead; that drops Claude
  Code's own instructions for using its tools, so it suits narrow
  print-mode workers better than coding sessions. `ReplaceSystemPrompt`
  without a `SystemPrompt` is an error.
- The system prompt is written to `launch/system-prompt.md` and passed as a
  file. With `WithInlineFlags()` it goes on the command line instead, see
  [Launching and secrets](launch.md).

## Subagents

An `Agent` becomes `agents/<name>.md`. `Name` and `Description` are
required: the description is what Claude reads to decide when to delegate.

```go
reviewer := settings.Agent{
    Name:           "reviewer",
    Description:    "Reviews a diff for bugs. Use after every change.",
    Tools:          []string{"Read", "Grep", "Glob", "Bash"}, // nil inherits every tool
    Model:          "opus",                                   // or "inherit"
    PermissionMode: settings.ModePlan,
    MaxTurns:       20,
    Effort:         "high", // low, medium, high, xhigh or max
    Color:          "purple",
    MCPServers: []json.RawMessage{
        json.RawMessage(`"tracker"`),                       // a server configured elsewhere, by name
        json.RawMessage(`{"lint":{"command":"lint-mcp"}}`), // or a definition
    },
    Prompt: "Review the diff. List bugs with file and line.",
}
```

- `Name` is at most 256 characters, with no `:` or `/`, and does not start
  with `-`.
- `Memory` is `user`, `project` or `local`; `Isolation` `worktree` runs the
  agent in a temporary git worktree; `Color` is one of red, blue, green,
  yellow, purple, orange, pink or cyan. Other values are errors.
- `Hooks` on an agent apply while it runs; they are validated like
  settings hooks (below).

`Agent.Render` returns the file on its own, which is handy for tests and
for tools that manage agents without a profile.

## Skills

A `Skill` is a directory: `SKILL.md` plus any supporting files. The name
is lowercase letters, digits and `-`, at most 64 characters.

```go
notes := settings.Skill{
    Name:         "release-notes",
    Description:  "Drafts release notes from the git log",
    WhenToUse:    "When asked for release notes or a changelog entry",
    AllowedTools: []string{"Bash(git log *)", "Bash(scripts/notes.sh)"},
    Body:         "Run scripts/notes.sh, then edit its output into prose.",
    Files: map[string]settings.File{
        "scripts/notes.sh":  {Data: notesScript, Mode: 0o755},
        "reference/tone.md": {Data: toneGuide},
    },
}
```

- `Files` keys are clean relative paths inside the skill directory;
  `SKILL.md` is reserved. A zero `Mode` is `0o600`, so give scripts
  `0o755`.
- Supporting files must use `ApplyReplace` (the zero value).
- `DisableModelInvocation` keeps Claude from loading the skill by itself;
  `UserInvocable: new(false)` hides it from the `/` menu. `Paths` are globs
  of files that activate it.
- `Skill.Render` returns `SKILL.md` only; the profile writes the files.

## Slash commands and output styles

A `Command` becomes `commands/<name>.md`; a name with `/` goes in a
subdirectory. An `OutputStyle` is selected by name with the `outputStyle`
setting:

```go
p.User.Commands = append(p.User.Commands, settings.Command{
    Name:         "git/fixup",
    Description:  "Creates a fixup commit",
    ArgumentHint: "<commit>",
    AllowedTools: []string{"Bash(git commit *)"},
    Body:         "Create a fixup commit for $ARGUMENTS.",
})
p.User.OutputStyles = append(p.User.OutputStyles, settings.OutputStyle{
    Name:                   "terse",
    Description:            "Short answers",
    KeepCodingInstructions: true,
    Body:                   "Answer in at most three sentences.",
})
p.Session = settings.MergeSettings(p.Session, &settings.Settings{OutputStyle: "terse"})
```

## Frontmatter

Typed fields come first in a fixed order, then the `Frontmatter` map's
keys, sorted. Values are written as JSON, which YAML reads unchanged, so
quoting is never a problem: an `ArgumentHint` of `<commit>` is written as
`argument-hint: "<commit>"`, with `<`, `>` and `&` as they are. Use
`Frontmatter` for keys this package does not type:

```go
reviewer.Frontmatter = map[string]any{"x-owner": "platform-team"}
```

Keys must be letters, digits, `_` and `-`, must not repeat a typed key
(`ErrConflict`), and values must encode as JSON. Parsing existing Markdown
files is out of scope: these types write, they do not read.

## Hooks

`Hooks` maps an event to matcher groups. Build it with `Hooks.Add`, which
appends to the group with exactly that matcher and skips a hook that is
already there, so adding is idempotent:

```go
hooks := settings.Hooks{} // Add on a nil Hooks panics
script := path.Join(cfgDir, "hooks", "lint.sh")
hooks.Add(settings.HookPostToolUse, "Edit|Write", settings.Hook{
    Type:    settings.HookCommand,
    Command: settings.ShellQuote(script),
    Timeout: 60,
})
hooks.Add(settings.HookPreToolUse, "Bash", settings.Hook{
    Type: settings.HookHTTP,
    If:   "Bash(git push *)", // only for pushes
    URL:  "https://policy.internal/claude/pre-push",
})
hooks.Add(settings.HookStop, "", settings.Hook{
    Type:    settings.HookCommand,
    Command: "/usr/local/bin/agent report-done",
})

p.Session = settings.MergeSettings(p.Session, &settings.Settings{Hooks: hooks})
p.User.Files = map[string]settings.File{
    "hooks/lint.sh": {Data: lintScript, Mode: 0o755},
}
```

Each handler type has required fields, and setting a field of another type
is an `ErrConflict`:

| Type | Required | Optional |
| ---- | -------- | -------- |
| `HookCommand` | `Command` | `Args` (run without a shell), `Async`, `AsyncRewake`, `Shell` |
| `HookHTTP` | `URL` | `Headers`, `AllowedEnvVars` |
| `HookMCPTool` | `Server`, `Tool` | `Input` (a JSON object) |
| `HookPrompt`, `HookAgent` | `Prompt` | `Model` |

Every type takes `Timeout` (seconds) and `StatusMessage`. `OnFailure`
(`continue` or `block`) applies to command, http and mcp_tool hooks only.
`Once` is honored only in skill frontmatter.

What the validator checks beyond the fields:

- The event is one of `KnownHookEvents()` (`ErrUnknownHookEvent`
  otherwise; render with `AllowUnknown()` to accept a newer event).
- Events that ignore matchers (`UserPromptSubmit`, `Stop`,
  `PostToolBatch`, `TaskCreated`, `TaskCompleted`, `TeammateIdle`,
  `WorktreeCreate`, `WorktreeRemove`, `MessageDisplay`, `CwdChanged`) must
  not have one other than `""` or `"*"`, because the hook would look
  filtered and is not.
- `If` holds one permission rule and is evaluated on tool events only
  (`PreToolUse`, `PostToolUse`, `PostToolUseFailure`, `PermissionRequest`,
  `PermissionDenied`, `PreSkillShellCommand`). Elsewhere the hook would never
  run, so it is an error.
- A matcher group without hooks is an error.

Matchers follow Claude Code: `"*"`, `""` or none match everything; names
made of letters, digits, `_`, `-`, spaces, `,` and `|` match exactly; any
other string is an unanchored JavaScript regular expression.

Commands are shell strings. Quote every value you splice in with
`ShellQuote`, which leaves plain words alone and single-quotes the rest.
Single quotes also stop the shell from expanding variables, so quote
values, not references such as `$CLAUDE_PROJECT_DIR`. To skip the shell
entirely, set `Args`: `Command` is then the executable and `Args` its
arguments.

When profiles merge, hooks merge per event and matcher: an overlay's hooks
are appended to the group with the same matcher, skipping equal ones.

## The status line

```go
p.Session = settings.MergeSettings(p.Session, &settings.Settings{
    StatusLine: &settings.StatusLine{
        Command:         "/usr/local/bin/agent status-line",
        RefreshInterval: 5, // seconds; zero re-runs only on changes
    },
})
```

`Type` is written as `"command"` when empty, and `Command` is required.
`SubagentStatusLine` takes the same type. Merging replaces a status line
whole rather than merging its fields.

## Other files

`Scope.Files` writes anything else, by clean relative path inside the
scope's directory: hook scripts, a `keybindings.json`, data a skill reads.
Each `File` has `Data`, `Mode` (zero is `0o600`) and `Apply`. A path that
collides with a generated file is an `ErrConflict`, and
`launch/manifest.json` is reserved for `Apply`'s own bookkeeping.
