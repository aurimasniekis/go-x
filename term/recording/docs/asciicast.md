---
title: Exporting asciicast
weight: 40
summary: "Turn a recording into an asciicast v2 or v3 file for asciinema and its web player: header options, how each record kind maps to events, and streaming large recordings."
---

[`ExportAsciicast`](../asciicast.go) writes records as an
[asciicast](https://docs.asciinema.org/manual/asciicast/v3/) file, the
format asciinema, its CLI player and its web player read.

```go
res, err := recording.Read(os.DirFS(dir), 0)
if err != nil {
    return err
}
f, err := os.Create("session.cast")
if err != nil {
    return err
}
defer f.Close()
err = recording.ExportAsciicast(f, slices.Values(res.Records), recording.AsciicastOptions{
    Title:    "deploy",
    TermType: "xterm-256color",
})
```

## Versions

`AsciicastOptions.Version` is 3 (the default) or 2. Version 3 is what
asciinema 3 writes: the size is in a `term` object and event times are
intervals since the previous event. Version 2 is read by older players:
`width` and `height` in the header and times counted from the start.

Version 3 intervals are rounded to milliseconds, as asciinema does, and the
rounding error is carried to the next event so the intervals add up to the
recording's length. Version 2 times keep microseconds.

## Header

The header's size comes from the first open or size record, its
`timestamp` (Unix seconds) from the first record. `AsciicastOptions` adds
`title`, `command`, `idle_time_limit`, `env` and the terminal type
(`term.type` in v3, `env.TERM` in v2). Leave `Env` empty unless whoever
plays the file may see those variables. When no size comes before the first
output, `Cols` and `Rows` give one, and 80 by 24 is the last resort.

## Events

| Record | v3 event | v2 event |
| ------ | -------- | -------- |
| output | `o` | `o` |
| open or size that changes the size | `r`, `"COLSxROWS"` | `r` |
| marker | `m`, its label | `m` |
| gap | `m`, `"gap: <why>"` | `m` |
| jump in sequence numbers (not followed by a gap record) | `m`, `"gap"` | `m` |
| trunc | `m`, `"truncated: <why>"` | `m` |
| close with an exit code | `x`, the code | `m`, `"exit <code>"` |
| close without one | `m`, `"closed"` | `m` |
| snap, unknown kinds | skipped | skipped |

A close marker ends in `": <reason>"` when the record has a reason. Markers
show as chapters in the web player, so a viewer sees where output may be
missing.

Asciicast output must be valid UTF-8, but terminal output arrives in
arbitrary chunks. The exporter holds back a character split across output
records until the next record completes it; a gap or trunc record (or a jump
in sequence numbers) ends the wait, as the missing bytes cannot complete it. Bytes that are not UTF-8 at all
become U+FFFD.

## Large recordings

`ExportAsciicast` takes an `iter.Seq[Record]` and reads it once, so a
recording never has to fit in memory. Feed it from `Scan` and keep the
scan's error:

```go
var scanErr error
recs := func(yield func(recording.Record) bool) {
    stop := errors.New("stop")
    _, err := recording.Scan(os.DirFS(dir), 0, func(r recording.Record) error {
        if !yield(r) {
            return stop
        }
        return nil
    })
    if err != nil && !errors.Is(err, stop) {
        scanErr = err
    }
}
if err := recording.ExportAsciicast(f, recs, recording.AsciicastOptions{}); err != nil {
    return err
}
return scanErr
```
