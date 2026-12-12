---
title: Validation, errors and experimental keys
weight: 60
summary: "What validation checks and why, reading ValidationError paths with Problems, the sentinel errors, keys newer than the package, and the experimental keys."
---

Claude Code is lenient in the wrong places: in `-p` mode it silently
ignores a settings file it cannot accept, and it skips malformed permission
rules and hooks without a word. A run then goes ahead with weaker
permissions or without its hooks. This package checks everything it
writes against what Claude Code accepts, and reports every problem at once
with a path to it.

## Where validation runs

| Call | Validates |
| ---- | --------- |
| `Profile.Render` | the whole profile; returns no bundle if anything is wrong (with `AllowUnknown`, unknown keys and hook events are warnings) |
| `Settings.Validate`, `MCPConfig.Validate` | one document |
| `Agent.Render`, `Skill.Render`, `Command.Render`, `OutputStyle.Render`, `RuleFile.Render` | one definition |
| `ParsePermissionRule` | one rule |

`Render` also knows which scope each settings document is in, and reports
keys Claude Code ignores there: `AutoMode`, `DenyInsteadOfPrompting` and a
`DefaultMode` of `auto` or `bypassPermissions` in project or local
settings, and `SkipDangerousModePermissionPrompt` in project settings. A
standalone `Settings.Validate` cannot tell, and does not report them.

`ParseSettings`, `ParseMCPConfig` and `ParseState` only decode: they return
an error wrapping `ErrSyntax` for input that is not a JSON object of the
right shape, and keep unknown keys. Validate what you parsed before you
trust it.

## Reading the problems

Validation returns the problems joined with `errors.Join`. Each one is a
`*ValidationError` with a `Path` and an `Err`; `Problems` lists them in
order:

```go
b, err := p.Render(layout)
if err != nil {
    problems := settings.Problems(err)
    if len(problems) == 0 {
        return err // not a validation problem: see below
    }
    for _, problem := range problems {
        log.Printf("%s: %v", problem.Path, problem.Err)
    }
    return fmt.Errorf("invalid profile: %w", err)
}
```

A profile with a bad effort level, a remote MCP server without a `Type` and
two credentials reports:

```text
session.effortLevel: settings: invalid configuration: unknown effort level "maximum"
mcp.mcpServers.docs.command: settings: invalid configuration: stdio servers need a command (a url without a type is read as stdio)
mcp.mcpServers.docs.url: settings: conflicting values: url is not a field of stdio servers
auth: settings: more than one credential: OAuthToken, APIKey are all set; set one
```

Paths start with the part of the profile: `user.`, `project.`,
`project.localSettings.`, `project.mcp.`, `session.`, `mcp.`, `state.`,
`auth`, `env.`, `settingSources[i]`, `addDirs[i]`, `pluginDirs[i]` and
`systemPrompt`. Below that they follow the JSON document: fields with dots,
list elements as `[i]`, and names that are not plain words quoted, as in
`state.projects["/srv/work"]` or `user.files["CLAUDE.md"]`. A standalone
`Validate` has no prefix (`hooks.PreToolUse[0].hooks[1].url`).

`Render` also returns two errors that are not validation problems, so
`Problems` finds nothing in them:

- `ErrLayout`, wrapped, for a `Layout` whose directories are not absolute,
  clean slash paths, or a profile with a `Project` and no `WorkDir`;
- `ErrPath`, wrapped, when a file of the tree is not allowed, such as a
  `Files` entry at `launch/manifest.json`, which `Apply` reserves.

## Sentinel errors

Every `ValidationError` unwraps to `ErrInvalid` and to one specific
sentinel, so `errors.Is(err, settings.ErrInvalid)` is true for any
validation failure and the specific sentinel tells you which kind:

| Sentinel | Meaning | Returned by |
| -------- | ------- | ----------- |
| `ErrInvalid` | any validation failure; alone, a bad value | validation |
| `ErrSyntax` | not the expected JSON, or an `Extra` value that is not JSON | `Parse*`, `UnmarshalJSON`, validation |
| `ErrRuleSyntax` | a malformed permission rule, or one Claude Code skips where it is | `ParsePermissionRule`, validation |
| `ErrUnknownHookEvent` | a hook event not in `KnownHookEvents()` | validation |
| `ErrUnknownKey` | a settings key Claude Code does not document | validation |
| `ErrConflict` | two values that exclude each other: an `Extra` key duplicating a typed field, a name used twice, a field of another hook or transport type, conflicting flags, a credential variable in an environment that `Auth` sets | validation |
| `ErrPath` | an unsafe or unclean path | validation, `NewTree`, `Render`, `Apply`, `ProtectRules` |
| `ErrAuth` | more than one credential in an `Auth` | validation |
| `ErrLayout` | a bad `Layout` | `Render`, `ProtectRules` |
| `ErrNotObject` | a file `Apply` must merge into is not a JSON object | `Apply`, `NewTree` |
| `ErrManifest` | `Apply`'s manifest cannot be read | `Apply` |

## Keys newer than this package

The list of known settings keys and hook events is a snapshot of Claude
Code 2.1.346. A key or event added later is an `ErrUnknownKey` or
`ErrUnknownHookEvent`, and `Render` refuses the profile by default, so a
typo in a key name never goes unnoticed.

To launch with keys newer than this package, render with `AllowUnknown`.
`Render` then writes unknown keys and hook events unchanged and lists them
in `Bundle.Warnings` instead of failing. Every other problem still fails
`Render`, including an unknown key whose `Extra` value is not valid JSON:

```go
b, err := p.Render(layout, settings.AllowUnknown())
if err != nil {
    return err // anything but an unknown key or hook event
}
for _, w := range b.Warnings {
    log.Printf("accepting %s: newer than claude/settings", w.Path)
}
```

`Warnings` holds the same `*ValidationError` values `Render` would have
returned, so `errors.Is(w, settings.ErrUnknownKey)` tells keys from hook
events. Log them: a misspelled key is a warning too, and Claude Code
ignores it. Prefer a newer version of this module when one knows the key.

When you validate a document yourself, filter the problems instead:

```go
var blocking []*settings.ValidationError
for _, problem := range settings.Problems(s.Validate()) {
    if errors.Is(problem, settings.ErrUnknownKey) || errors.Is(problem, settings.ErrUnknownHookEvent) {
        log.Printf("accepting %s: newer than claude/settings", problem.Path)
        continue
    }
    blocking = append(blocking, problem)
}
```

## Experimental keys

Fields and values whose doc comment starts with "Experimental:" rely on
behavior Claude Code does not document. They were observed in the version
named and may change or disappear in any release. Nothing in this package
is gated on a version; doc comments name the release a key needs.

All of them are in `State`, the patch for `.claude.json`:

| Field | Key | Effect |
| ----- | --- | ------ |
| `HasCompletedOnboarding` | `hasCompletedOnboarding` | skips the first-run screens |
| `Theme` | `theme` | skips the theme picker |
| `LSPRecommendationDisabled` | `lspRecommendationDisabled` | stops the mid-session language server recommendation dialog (read from 2.1.336) |
| `CodeModeCaveatsAccepted` | `codeModeCaveatsAcceptedV1` | accepts the Code Mode opt-in |
| `CodeModeAutoModeCaveatAccepted` | `codeModeAutoModeCaveatAcceptedV1` | accepts the Code Mode auto mode caveat |

`UnattendedState` sets the first three, which is what makes an interactive
session start without a person. Trust itself
(`projects.<path>.hasTrustDialogAccepted`) is documented.

Code Mode is an experimental Claude Code feature. A session started with
`CLAUDE_CODE_EXPERIMENTAL_CODE_MODE` in its environment stops at a dialog
unless both caveats are recorded as accepted:

```go
codeMode := settings.Profile{
    Env: map[string]string{"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE": "1"},
    State: settings.State{
        CodeModeCaveatsAccepted:        new(true),
        CodeModeAutoModeCaveatAccepted: new(true),
    },
}
p = settings.MergeProfiles(p, codeMode)
```

Since `.claude.json` is merged and never pruned, an experimental key that a
later Claude Code ignores is harmless. One that changes meaning is not:
when you upgrade Claude Code past the version this package names, check
the unattended path end to end before relying on it, for example with the
integration tests in [integration_test.go](../integration_test.go).

Other keys that need a recent Claude Code are documented, not
experimental: `Permissions.DenyInsteadOfPrompting` needs 2.1.319 or later.
Claude Code itself marks `HookAgent` hooks experimental.
