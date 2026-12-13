# term/recording

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/term/recording.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/term/recording)

Record a terminal's raw output durably and cheaply, read it back, give a
late viewer a tail it can draw, fan records out to live viewers without
slowing the recorder, and export asciicast files for asciinema players.
The package knows bytes, sizes and gaps, not the program being recorded.
One dependency: `github.com/klauspost/compress`, for the default zstd codec.

## Install

```sh
go get github.com/aurimasniekis/go-x/term/recording@latest
```

## Usage

Record a session: open a directory, add records as the terminal produces
them, flush on a timer, close at the end.

```go
w, err := recording.Open(dir) // zstd segments, numbering continues after a restart
if err != nil {
    return err
}
defer w.Close()

rec, err := w.Add(recording.Record{Kind: recording.KindOpen, Cols: 120, Rows: 40})
hub.Publish(runID, rec) // live viewers, never blocks

// for each chunk of output:
rec, err = w.Add(recording.Record{Kind: recording.KindOutput, Data: chunk})
hub.Publish(runID, rec) // publish even when err != nil: a failing disk never stops the run

// once a second:
_ = w.Flush()

// at the end:
rec, _ = w.Add(recording.Record{Kind: recording.KindClose, ExitCode: &code, Reason: "exited"})
```

Read it back, all of it or one record at a time:

```go
res, err := recording.Read(os.DirFS(dir), 0)          // res.Records, res.Gaps, res.Truncated
_, err = recording.Scan(os.DirFS(dir), after, func(r recording.Record) error { ... })
```

Show a late viewer the end of a long recording, drawn correctly:

```go
tail, err := recording.Tail(os.DirFS(dir), 256<<10)   // the last 256 KiB of output
// size the viewer's terminal to tail.Cols x tail.Rows, then:
term.Write(tail.Prelude())                             // alternate screen, cursor, mouse, paste modes
for _, r := range tail.Records { ... }
```

Follow it live with a `Hub`, and export it for asciinema:

```go
v := hub.Subscribe(runID, 0)
defer v.Close()
for r := range v.C { ... }                             // v.TakeLagged() says when to catch up from storage

err = recording.ExportAsciicast(f, slices.Values(res.Records), recording.AsciicastOptions{Version: 3})
```

## Behaviour

- **Format**: a directory of segments `seg-000001.jsonl.zst`, ...; each
  flush is one compressed frame of JSON lines with `seq`, `t` (Unix
  microseconds), `k` (kind) and kind-specific fields; output is base64.
- **Segment suffix**: `WithSegmentSuffix(".smrec")` writes
  `seg-000001.smrec.zst` (go-spaceman's names); readers accept `.jsonl` and
  `.smrec` segments, also mixed in one directory.
- **Remote segments**: `ReadSegments`, `ScanSegments` and `TailSegments`
  read named segments through an opener; `LastSeq` returns the last
  sequence number of one segment.
- **Codecs**: `Zstd` (default, `.zst`), `Gzip` (`.gz`) and `None` are built
  in; readers choose by file name, so old gzip recordings keep opening. Plug
  in any other compressor with `WithCodec`. Zstd uses
  `github.com/klauspost/compress`, the module's one dependency.
- **Durability**: every flush is synced, and so is the directory when a
  segment is created or removed; `Open` syncs what it reads back before
  counting it as stored. A crash loses at most the frame being written,
  and readers report it as `Truncated` instead of failing.
- **Failures never reach the recorded program**: while the disk fails,
  `Add` keeps numbering and returning records (with the error) and retries
  after a backoff; `Stored` never counts a record that is not on disk.
- **Receivers**: `Append` keeps a sender's sequence numbers and skips
  repeats, so re-shipping after a reconnect is safe.
- **Quota**: `WithMaxBytes` ends the recording with a `trunc` record.
- **Live fan-out**: `Hub` never blocks the publisher and copies the
  output it hands on; a full viewer is
  marked lagged and catches up from storage. Transports stay in your app.
- **Asciicast**: versions 2 and 3; gaps and truncation become markers, a
  close becomes an exit event (v3).
- **Tests**: `WithClock` and `WithCreate` make time and disk failures
  deterministic.

## Guides

The guides in [`docs/`](docs) cover the format and codecs, writing
recordings (recorders, receivers, failures, quotas, restarts), live
viewers and late joiners, and asciicast export. They are also published on
the [docs site](https://aurimasniekis.github.io/go-x/modules/term/recording/).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
