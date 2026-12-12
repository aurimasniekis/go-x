# claude/dialog

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/claude/dialog.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/dialog)

Recognize Claude Code's interactive dialogs in terminal screen text:
whether a session waits at a dialog, which one, and, only when you opt in
per dialog, the keys that answer the known safe ones. Pure functions over
the text herdr-core's `terminal.read` returns; it never reads a terminal or
types. Standard library only.

Screen texts were read from Claude Code 2.1.316 to 2.1.336. Experimental:
the registry follows Claude Code's interface.

## Install

```sh
go get github.com/aurimasniekis/go-x/claude/dialog@latest
```

## Usage

Classify a screen. By default nothing is answered: `Result.Keys` stays
empty, and an `Unknown` dialog is something to report to a person.

```go
screen, err := client.Read(ctx, core.ReadRequest{Terminal: term})
if err != nil {
    return err
}
c := dialog.Context{
    Version: "2.1.336",                 // claude --version
    Dirs:    []string{workDir, notesDir}, // directories you set up for the session
    Home:    home,
}
r := dialog.Classify(screen.Text, c)
switch r.Kind {
case dialog.None: // no dialog
case dialog.Known: // r.ID, r.Choice: a known dialog with a safe answer
case dialog.Unknown: // r.Signal says why; r.Lines for the report
}
```

Opt in to answering, per entry, with a `Classifier`, and send the keys
yourself:

```go
cl := dialog.Classifier{Answer: []string{dialog.IDThemePicker, dialog.IDAddDirTrust}}
if r := cl.Classify(screen.Text, c); len(r.Keys) > 0 {
    _, err = client.Keys(ctx, term, r.Keys...)
}
```

What is never answered: permission and tool prompts, login and credential
prompts, the trust of MCP servers or hooks, any dialog the registry does not
know, and a known dialog whose answer is not safe for the `Context` (a
directory you did not provision, managed settings you do not trust).

| Entry | Answer |
| ----- | ------ |
| `theme_picker` | "Auto (match terminal)" |
| `add_dir_trust` | "Yes, add it" for a directory in `Context.Dirs` only |
| `code_mode_optin` | "Yes" with `Context.CodeMode`, otherwise "No, start without it" |
| `auto_mode_env_onboarding` | "Not now" |
| `managed_settings` | "Yes" only when every listed setting is in `Context.TrustedSettings` |
| `lsp_plugin_recommendation` | "Not now" |

## Guides

- [Classifying a screen](https://aurimasniekis.github.io/go-x/modules/claude/dialog/classifying/): when to look, what each
  result means and what to do with it.
- [Answering dialogs](https://aurimasniekis.github.io/go-x/modules/claude/dialog/answering/): opting in, the default registry,
  the never-answer list and checking that an answer worked.
- [Custom entries](https://aurimasniekis.github.io/go-x/modules/claude/dialog/entries/): recognizing and answering dialogs the
  default registry does not know.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
