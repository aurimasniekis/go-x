---
title: Recording format and codecs
weight: 10
summary: "What a recording directory holds: segments, frames, the record kinds and their fields, sequence numbers and gaps, and the zstd, gzip and plug-in codecs."
---

A recording is a directory. Everything in it that the package reads is a
segment file; other files are ignored, so an application may keep its own
metadata next to them.

## Segments and frames

Segments are named `seg-NNNNNN.jsonl` plus the codec's suffix:
`seg-000001.jsonl.zst` with the default zstd codec,
`seg-000001.jsonl.gz` with gzip, `seg-000001.jsonl` with `None`. Numbers start at 1, have at least six digits and order the
segments. A [`Writer`](../writer.go) starts a new segment when it opens,
and after the current one reaches 8 MiB compressed or five minutes of age
(`WithSegmentLimits`).

The `.jsonl` part is the segment suffix. `WithSegmentSuffix(".smrec")`
makes the Writer name segments `seg-000001.smrec.zst`, as go-spaceman
does; the record JSON is identical. Readers (`Scan`, `Read`, `Tail`,
`Segments`, `Open`) accept both `.jsonl` and `.smrec` segments, also mixed
in one directory (ordered by number), and any other suffix passed with
`WithSegmentSuffix`.

Each flush appends one frame to the current segment: the buffered records,
compressed as one unit, then synced. A frame is one zstd frame (or one
gzip member), so standard tools read a segment as a whole:

```sh
zstd -dc seg-000001.jsonl.zst | head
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
reader for a whole segment, and the file suffix. `Zstd` (the default),
`Gzip` and `None` are built in, and readers always know all three by file
suffix, so `.zst` and `.gz` recordings open with no registration. Pass
`recording.WithCodec(recording.Gzip())` to `Open` to write gzip instead.
Segments of different codecs can share a directory, so switching codecs
needs no migration: a writer that reopens a gzip recording continues it
with zstd segments.

Zstd uses `github.com/klauspost/compress/zstd`, a pure-Go library with no
dependencies of its own; it is the module's only dependency, which is why
the module is in the `feature` tier. Zstd compresses terminal output about
as well as gzip and decodes faster, which is why it is the default. It
caps what a reader will allocate: frames may declare a window of up to
8 MiB and decode to at most 64 MiB, which covers this package's own frames
(1 MiB window) and the `zstd` command line tool up to level 19. A segment
with a larger window (`zstd --long`) or a damaged window field ends as
`Truncated` at that frame instead of allocating up to 512 MiB.

Readers pick the codec by the file suffix alone, not by magic bytes: a gzip
file named `.zst` reads as no records, `Truncated`. Whatever the codec, a
line of more than 32 MiB ends the segment as `Truncated`, so a small
compressed segment cannot expand into unbounded memory. The Writer enforces
the same limit: `Add` and `Append` reject a record whose encoded line is
longer (about 24 MiB of `Data`) with `ErrInvalid`, so split larger output
into several records.

Other formats plug in by implementing the interface and passing it to
`WithCodec` (to readers too, so they learn its suffix):

```go
type lz4Codec struct{}

func (lz4Codec) NewWriter(w io.Writer) io.WriteCloser { return newLZ4Writer(w) }
func (lz4Codec) NewReader(r io.Reader) (io.ReadCloser, error) { return newLZ4Reader(r) }
func (lz4Codec) Ext() string { return ".lz4" }
```

If the writer returned by `NewWriter` has a `Reset(io.Writer)` method, the
`Writer` reuses it for later frames. A codec must decode concatenated frames
as one stream and return what it decoded before a damaged last frame
before it reports an error. zstd and gzip both do.
