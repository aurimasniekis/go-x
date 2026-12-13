---
title: Finding sessions
weight: 30
summary: "Discover the session ID Codex chose, from CODEX_HOME/sessions, to resume it later."
---

Codex chooses its own session ID. After starting it, call
`FindSession(os.DirFS(home), startedAt)` with the time just before launch:
it returns the newest session that started at or after that time.

```go
s, err := settings.FindSession(os.DirFS(home), startedAt, settings.InDir(workDir))
if errors.Is(err, settings.ErrNoSession) {
    // not written yet: try again shortly
}
// resume with: codex resume <s.ID>
```

Sessions are `sessions/YYYY/MM/DD/rollout-<time>-<id>.jsonl`. The start and
the working directory come from the first line of the file (the
`session_meta` record, in both the current and the older layout); the file
name is the fallback. `InDir` restricts the search to one working directory,
which separates concurrent runs. Pass the clock yourself: the function reads
no wall clock.
