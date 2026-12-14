---
title: Writing CODEX_HOME
weight: 20
summary: "Apply writes the bundle's files atomically with exact modes, tracks what it owns in a manifest, and removes stale files and shell snapshots."
---

`Apply(ctx, root, bundle)` writes into the `CODEX_HOME` directory `root`
(absolute and clean), creating it with mode 0700. It is local file I/O.

- Files are written atomically (temporary file, then rename) with exactly
  their mode, whatever the umask or the mode of the file they replace.
- `launch/manifest.json` records the files Apply wrote. The next Apply
  removes the ones the new bundle no longer has (and directories left
  empty) and nothing else: `config.toml`, `history.jsonl`, `sessions/` and
  a ChatGPT login stay.
- The manifest is written first, naming old and new files, and narrowed at
  the end, so an interrupted Apply never leaves an owned file unknown.
- `shell_snapshots` is always removed.
- `Auth.Clear` also removes `auth.json` and `auth.lock` even if Apply did
  not write them.
- Every path is confined to `root`: a symbolic link leading out gives
  `ErrPath`. A manifest that cannot be read gives `ErrManifest`; delete it to
  start over (what it owned then stays on disk).

Do not run Apply concurrently on one directory.
