---
title: Recording format and codecs
weight: 10
summary: "What a recording directory holds: segments, frames, the record kinds and their fields, sequence numbers and gaps, and how to plug in zstd or another codec."
---

A recording is a directory. Everything in it that the package reads is a
segment file; other files are ignored, so an application may keep its own
metadata next to them.

## Segments and frames

Segments are named `seg-NNNNNN.jsonl` plus the codec's suffix:
`seg-000001.jsonl.gz` with the default gzip codec, `seg-000001.jsonl`
with `None`. Numbers start at 1, have at least six digits and order the
segments. A [`Writer`](../writer.go) starts a new segment when it opens,
and after the current one reaches 8 MiB compressed or five minutes of age
(`WithSegmentLimits`).

Each flush appends one frame to the current segment: the buffered records,
compressed as one unit, then synced. With gzip a frame is one gzip member,
so standard tools read a segment as a whole:

```sh
gzip -dc seg-000001.jsonl.gz | head
```

A crash during a flush leaves a torn last frame. Readers return everything
before it and set `Result.Truncated`; they never fail on it. A writer that
opens the directory later starts a new segment, so the torn one is never
written to again.

## Records

Every line is one [`Record`](../record.go) as JSON. Empty fields are left
out, and `d` is base64 because output is raw bytes (escape sequences,
partial UTF-8 and all):

| Kind | `k` | Fields | Meaning |
| ---- | ----- | ------ | ------- |
| `KindOpen` | `open` | `cols`, `rows`, `meta` | The recording starts at this size |
| `KindOutput` | `o` | `d` | Output, exactly as written |
| `KindSize` | `size` | `cols`, `rows` | The terminal was resized |
| `KindGap` | `gap` | `why` | Output may be missing here |
| `KindMarker` | `marker` | `label` | A named point (chapter, bookmark) |
| `KindTrunc` | `trunc` | `why` | The recording stopped early (`quota`) |
| `KindClose` | `close` | `exit_code`, `reason` | The program ended |
| `KindSnap` | `snap` | | Reserved for keyframes; not written in v0 |

Every record has `seq` and `t` (Unix microseconds). `meta` is a map of
strings on any record that the package never reads: put the ID of what is
recorded on the open record, for example.

```json
{"seq":1,"t":1767225600000000,"k":"open","cols":120,"rows":40,"meta":{"id":"session-1"}}
{"seq":2,"t":1767225600012000,"k":"o","d":"aGVsbG8NCg=="}
{"seq":3,"t":1767225601000000,"k":"size","cols":100,"rows":30}
{"seq":5,"t":1767225602000000,"k":"gap","why":"reattach"}
{"seq":6,"t":1767225603000000,"k":"close","exit_code":0,"reason":"exited"}
```

## Sequence numbers and gaps

Sequence numbers start at 1 and go up by one, across segments and across
restarts of the writer. Readers count two kinds of gap in `Result.Gaps`:
a jump in sequence numbers (above, 3 to 5: records the sender numbered but
nobody stored) (not the jump to a trunc record, which a receiver quota numbers with the
highest dropped number and which explains itself) and an explicit gap record (the recorder knew output was
lost, for example while it reattached to the terminal). Both mean the same
to a viewer: what follows may not draw correctly until the program repaints.

`Read`, `Scan` and `Tail` take an `fs.FS`. Use `os.DirFS(dir)` for a
directory, or an `fs.FS` of your own for segments archived in an object
store; `Segments` and `SegmentIndex` give the names to archive and the
number to continue from (`WithResume`).

## Codecs

A [`Codec`](../codec.go) has three methods: a writer for one frame, a
reader for a whole segment, and the file suffix. Readers always know
`None` and `Gzip`; pass any other codec to them with `WithCodec`, the
same option that makes a `Writer` write it. Segments of different codecs
can share a directory, so switching codecs needs no migration.

The module has no dependencies, so zstd lives in your code. With
`github.com/klauspost/compress/zstd` it is a few lines:

```go
type zstdCodec struct{ dec *zstd.Decoder } // a shared decoder, created once

func (zstdCodec) NewWriter(w io.Writer) io.WriteCloser {
    enc, _ := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
    return enc // *zstd.Encoder has Reset(io.Writer): the Writer reuses it
}

func (c zstdCodec) NewReader(r io.Reader) (io.ReadCloser, error) {
    dec, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
    if err != nil {
        return nil, err
    }
    return dec.IOReadCloser(), nil
}

func (zstdCodec) Ext() string { return ".zst" }
```

A codec must decode concatenated frames as one stream and return what it
decoded before a damaged last frame before it reports an error. gzip and
zstd both do.
