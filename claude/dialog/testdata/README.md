# Screen fixtures

Screens as herdr-core's `terminal.read` returns them (the visible screen,
no history), one file per case. Every file is re-made by hand for this
repository: the dialog texts, options and footers are Claude Code's, from
the version in each registry entry; the layout is simplified, and paths,
plugin names, marketplace names and URLs are placeholders.

- `theme.txt`: the first-run theme picker (weak option block, preview box).
- `login.txt`: the login method choice (never answered).
- `add-dir.txt`: the trust question for a directory passed with `--add-dir`.
- `idle.txt`: the input prompt of an idle session (not a dialog).
- `code-mode.txt`: the experimental Code Mode opt-in.
- `auto-mode-env.txt`: "Teach auto mode about your environment?".
- `lsp-2.1.317.txt`, `lsp-2.1.336.txt`: the LSP plugin recommendation in
  its two wordings.
- `managed-telemetry.txt`, `managed-settings.txt`: the managed-settings
  approval in its two layouts.
- `permission.txt`: a tool permission prompt (never answered).
- `unknown.txt`: a dialog no entry knows.
- `transcript.txt`: a dialog quoted in the transcript above the input box
  (not a dialog).
