# claude/transcript

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/claude/transcript.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/transcript)

Find and scan Claude Code session transcripts incrementally: typed records, token usage and cost, and usage-limit detection.

Claude Code appends every session, interactive or `claude -p`, to
`<config dir>/projects/<project key>/<session id>.jsonl`. This module
locates that file, reads new records from a byte offset with caps on line
length and bytes per scan, and derives per-model token usage and the
usage-limit state from them. It uses only the standard library.

> **Experimental.** The transcript format is undocumented and changes
> between Claude Code releases. The module decodes an allowlisted subset,
> ignores everything else, and was last checked against Claude Code
> 2.1.346 (`transcript.TestedVersion`).

## Install

```sh
go get github.com/aurimasniekis/go-x/claude/transcript@latest
```

## Usage

```go
fsys := os.DirFS(configDir) // the CLAUDE_CONFIG_DIR of the session
path, err := transcript.Find(fsys, settings.ProjectKey(projectDir), sessionID)
if err != nil {
    return err // errors.Is(err, transcript.ErrNotFound) when there is none
}
f, err := fsys.Open(path)
// ... f is an *os.File, which is an io.ReaderAt

scanner := transcript.NewScanner(f.(io.ReaderAt), savedOffset)
var limits transcript.LimitTracker
for rec, err := range scanner.All() {
    if err != nil {
        return err
    }
    limits.Feed(rec)
}
savedOffset = scanner.Offset() // continue from here next time

if l, ok := limits.Limit(); ok {
    fmt.Println("limited:", l.Kind, l.ResetsAt)
}
```

`transcript.SumUsage(scanner.All())` folds the same records into a
`Usage`: tokens per model, counting each streamed message once, and
Claude's own cost estimate.

## Guides

- [Finding and scanning transcripts](docs/scanning.md): locate files, resume
  from an offset, caps, remote files.
- [Usage and limits](docs/usage-and-limits.md): fold token usage, track
  limits, resume after a restart and plug in your own classifier.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
