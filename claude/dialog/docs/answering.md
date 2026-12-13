---
title: Answering dialogs
weight: 20
summary: "Opt in to answers per entry, what each default entry answers and why, the never-answer list, and the managed-settings and directory-trust rules."
---

Answering is off by default. `Classify` and the zero `Classifier`
classify only; `Result.Keys` stays empty. A program answers a dialog
only for entries it names:

```go
cl := dialog.Classifier{Answer: []string{
    dialog.IDThemePicker,
    dialog.IDCodeModeOptIn,
}}
r := cl.Classify(screen, c)
if r.Kind == dialog.Known && len(r.Keys) > 0 {
    if _, err := client.Keys(ctx, term, r.Keys...); err != nil {
        return err
    }
}
```

Keys are herdr-core key names (`up`, `down`, `enter`) that move the
cursor from where it is to the chosen option and confirm it.

## What the default entries answer

Every answer grants nothing the caller did not set up already, and
none writes Claude Code's configuration.

| ID | Dialog | Answer |
| -- | ------ | ------ |
| `theme_picker` | First-run text style picker | "Auto (match terminal)" |
| `add_dir_trust` | "Adding a new directory:" for an untrusted `--add-dir` | "Yes, add it" for a directory in `Context.Dirs`; declined otherwise |
| `code_mode_optin` | "Code Mode (experimental)" | "Yes, turn on Code Mode" with `Context.CodeMode`, otherwise "No, start without it" |
| `auto_mode_env_onboarding` | "Teach auto mode about your environment?" | "Not now": not "Yes" (it starts an interactive scan), not "Don't show again" (it writes the configuration) |
| `managed_settings` | "Managed settings require approval" | "Yes, I trust these settings" only when every listed setting is trusted; declined otherwise |
| `lsp_plugin_recommendation` | "LSP plugin recommendation" (both wordings) | "Not now": installs and stores nothing |

The best answer is not to see these dialogs at all: `claude/settings`
(`Unattended`, `UnattendedState`) seeds the theme, onboarding and
trust state so Claude Code does not ask. Answering is the safety net
for what the seeds miss.

## The never-answer list

`Never` matches words and phrases on a dialog's lines: permission and
tool prompts ("Do you want to proceed?", "Allow once", "Bash command"),
login and credentials ("login", "sign in", "API key", "token",
"password"), and the trust of MCP servers or hooks. Such a dialog is
`Unknown` with `Signal` `never_list`, whatever the registry or the
opt-ins say.

The list errs on the side of not answering. The only way past it is an
entry's `NeverExempt` patterns, which set aside whole lines of the
entry's own fixed text; any listed word on another line still blocks the
answer. Only `managed_settings` uses it: its title, list heading and
summary contain "approval" and "Approving".

## Directory trust

`add_dir_trust` takes the directory from the dialog (joined when it wraps)
and accepts it only when it is exactly one of `Context.Dirs` after
cleaning. A terminal can wrap a path at a space as well as inside a word, so
when the path wraps, a break that does not follow a `/` is read both
joined and with a space, and every reading must be provisioned; otherwise
the dialog is declined (a path shown as `.../my` and `dir` does not
match a provisioned `.../mydir` alone). A path with `..`, `.`, doubled or trailing separators is
declined because Claude Code may resolve it differently, and `~/` is
expanded only with `Context.Home`. Pass real paths: Claude Code shows the
path it resolved, and on macOS `/tmp` is `/private/tmp`.

## Managed settings

When an organization's server-managed settings can run code or redirect
traffic, Claude Code asks before it applies them. `managed_settings`
accepts only when:

- the dialog has exactly one of the two known layouts (title, intro, one
  list of settings, one known "Only accept if" line, a summary whose counts
  add up to the listed settings, and the options);
- every listed setting is in `Context.TrustedSettings`, compared without
  white space (a setting wrapped over two lines still matches).

Anything else, including an extra line of prose, is declined and
reported. Configure `TrustedSettings` with the lines as the dialog shows
them, for example `OTEL_EXPORTER_OTLP_ENDPOINT=https://telemetry.example.com/v1`.

## Check the answer

Read the screen again after sending keys. If `Classify` still reports
the same `ID`, the keys did not land (the dialog moved, or the session
redrew): report the dialog instead of repeating the keys.
