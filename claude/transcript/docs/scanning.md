---
title: Finding and scanning transcripts
weight: 10
summary: "Locate a session's transcript file, read it incrementally from a saved byte offset, bound the work with line and byte caps, and scan files on other machines."
---

## Find the file

Claude Code keeps a session at `projects/<project key>/<session id>.jsonl`
inside its config directory. `Find` takes an `fs.FS` rooted at that
directory, so tests can use `fstest.MapFS` and applications
`os.DirFS(configDir)`:

```go
path, err := transcript.Find(os.DirFS(configDir), key, sessionID)
```

`key` is the project directory name, which `settings.ProjectKey` from
`claude/settings` computes. With an empty key every project is searched;
if a resumed session left files in several projects, the most recently
modified one is returned. A missing file gives an error that satisfies
`errors.Is(err, transcript.ErrNotFound)`; a session ID or key that is
not a single path element is rejected, so a caller-supplied ID cannot
escape the directory.

## Read incrementally

`NewScanner(r io.ReaderAt, from int64, ...)` reads from byte `from`.
`All` is an iterator of `(Record, error)`:

```go
s := transcript.NewScanner(f, offset)
for rec, err := range s.All() {
    if err != nil { return err }
    // use rec
}
offset = s.Offset()
```

- Only **complete lines** are consumed. A last line with no newline is
  Claude Code still writing; it is left for the next scan, so `Offset`
  always sits on a line start and can be stored as is.
- Lines that are not JSON objects, or longer than the line cap, are
  skipped and counted by `Skipped`; the scan goes on.
- A read error ends the iteration with a final error pair. The offset stays
  after the last good line, so the scan can simply be retried.
- `All` can be called again on the same scanner to read what was appended.

Every `Record` carries `Offset` and `Size` of its line and the whole
line in `Raw`, for fields the module does not decode.

## Caps

| Option | Default | Effect |
| ------ | ------- | ------ |
| `WithMaxLine(n)` | 8 MiB | Lines longer than `n` bytes are skipped without being buffered. |
| `WithMaxBytes(n)` | none | A scan stops after the line that crossed `n` bytes; call `All` again to continue. |

## Remote transcripts

The scanner needs an `io.ReaderAt`. For a file on another machine,
adapt whatever reads it (an SFTP file, or a ranged `tail -c +N` run
through `hostexec`) to `ReadAt`, or copy the new bytes into a
`bytes.Reader` and add the previous offset yourself.
