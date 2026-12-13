---
title: Writing recordings
weight: 20
summary: "Run a recorder: add, publish and flush records; what happens when the disk fails or fills, quotas, restarts, and storing another recorder's records on a receiver."
---

A [`Writer`](../writer.go) appends records to one recording directory.
It is safe for concurrent use and never waits for readers or viewers.
Use one Writer per directory at a time: two Writers number their records
independently and would interleave them. A rotation skips segment numbers
another Writer already created, but nothing makes the two recordings one.

A record's encoded line is at most 32 MiB (about 24 MiB of `Data`):
`Add` and `Append` reject a larger record with `ErrInvalid` before it is
numbered or stored.

## A recorder

A recorder owns the terminal: it adds an open record, then one output
record per chunk it reads, size records when the terminal is resized, and
a close record at the end.

```go
w, err := recording.Open(dir)
if err != nil {
    return err
}
defer w.Close()

publish := func(r recording.Record) {
    rec, err := w.Add(r)
    if err != nil {
        log.Warn("recording", "err", err) // the disk failed; the run goes on
    }
    hub.Publish(runID, rec) // even after an error: rec is numbered
}

publish(recording.Record{Kind: recording.KindOpen, Cols: cols, Rows: rows})

ticker := time.NewTicker(time.Second)
defer ticker.Stop()
for {
    select {
    case chunk, ok := <-output:
        if !ok {
            publish(recording.Record{Kind: recording.KindClose, ExitCode: &code, Reason: "exited"})
            return w.Close()
        }
        publish(recording.Record{Kind: recording.KindOutput, Data: chunk})
    case <-ticker.C:
        _ = w.Flush()
    }
}
```

Records are buffered in memory and reach the disk on `Flush`, on `Close`,
and on their own once 64 KiB (`FlushBytes`) are buffered. Flush on a timer
so that quiet output is durable too: a crash loses at most what was added
since the last flush. Readers, including a late viewer's catch-up, only see
flushed records, so flush before reading as well.

`Add` stamps a record with the clock when its `T` is 0 and returns it
with its sequence number. When the program has ended, add a close record
before `Close`; `Close` itself writes none. `Writer.Closed` tells a
recorder that restarts whether the end was already recorded.

## Slow disks

The Writer holds its lock while it writes and syncs a frame. A call can
therefore wait for one flush on a slow disk: `Add` when its record fills
the buffer (64 KiB), and any call while a timer's `Flush` runs. When the
terminal read loop must never stall, call `Add` from a goroutine of its
own and feed it through a channel. The Writer keeps a record's `Data`
until it flushes, so don't reuse that buffer after `Add`.

## When the disk fails

A full disk or an I/O error never fails the recorded program:

- The failed flush returns the error, and the segment is cut back to its
  last successful sync (or removed when nothing of it was synced), so no
  half-written frame is left for a later reader to misread.
- While the failure lasts, `Add` still numbers each record and returns it,
  together with the error. Publish it anyway: live viewers and any remote
  copy still get it. It is only missing from the local copy.
- After the retry wait (`WithRetry`, 5 s by default, doubling after each
  failure in a row up to a minute), the next `Add`, `Flush` or `Close`
  clears the error and the next flush starts a new segment, so a recorder
  that flushes on a timer recovers while its program is quiet.

The records numbered during the failure are a gap in the local copy, and
readers count it. `Writer.Stored` stays below that hole for the rest of
the writer's life: it only ever counts records that are durably on disk
with nothing missing below them.

## Quotas

`WithMaxBytes(n)` bounds the compressed size of the whole recording,
segments already in the directory included. When a flush would pass it,
the Writer drops what is buffered, writes a `trunc` record with `why`
`quota` and stores nothing more but a close record. A close record that
is already buffered is not dropped: it is written right after the trunc
record and keeps its number, and the trunc record then takes the number of
the last record dropped before it (when only the close record was
buffered, no trunc record is written). `Add` then returns a
zero record (`Seq` 0) and no error; `Hub.Publish` skips such records.
Take the trunc record with `Writer.Truncation` to pass it on like the
others.

Under `Append` the trunc record takes the sequence number of the last
record it drops (the highest the sender used), never a number above what the sender shipped, so a close
record the sender ships later keeps its number and is stored.

## Restarts

`Open` on an existing recording continues it: new records are numbered
after the last one on disk and go into a new segment. A torn last frame
from a crash is simply left behind. When older segments were moved
elsewhere (archived to an object store), `WithResume(seq, segment)` says
where numbering and segments continue.

## Reading segments without a directory

`Scan`, `Read` and `Tail` take an `fs.FS`. For segments that live
elsewhere (an object store, say), `ScanSegments`, `ReadSegments` and
`TailSegments` take segment file names in recording order and an opener
that returns each one's bytes:

```go
open := func(name string) (io.ReadCloser, error) { return bucket.Get(ctx, prefix+name) }
res, err := recording.ReadSegments(names, open, afterSeq)
```

A name must look like `seg-000001.smrec.zst` (suffixes as in the format
guide), or the call returns `ErrInvalid`. `LastSeq(r)` returns the last
sequence number of one segment read from `r` (decoded with `WithCodec`,
default zstd) so a receiver can tell where a copy ends; it decodes the whole
segment. For a local directory, `Open` then `Writer.Seq` gives the same
for the whole recording.

## A receiver

A central service that stores records shipped by recorders uses `Append`
instead of `Add`: it keeps the sender's sequence numbers. Records at or
below the last one are skipped (`Append` returns false), so a sender can
ship everything above its last acknowledgement again after a reconnect. A
jump is kept, and readers count it as a gap.

```go
for _, r := range batch {
    if _, err := w.Append(r); err != nil {
        return w.Stored(), err // see below
    }
}
if err := w.Flush(); err != nil {
    return w.Stored(), err
}
return w.Stored(), nil // acknowledge this to the sender
```

Acknowledge `Stored`, never `Seq`: only `Stored` promises the records
are on disk. The sender may forget every record at or below it.

A write failure is final for `Append`: the lost records exist only at the
sender, and a receiver that carried on would store later records above a
hole. Drop the Writer, call `DropUnsynced` until it succeeds, and open a
new one on the directory; its `Stored` tells the sender where to ship from.

When a recorder lost records that a receiver already stores (its disk
failed, then it restarted), `SkipTo(receiverStored)` makes it continue
above the receiver's numbers instead of numbering records again.

## Testing recorders

`WithClock` replaces `time.Now` for stamps, segment ages and retry
waits, and `WithCreate` replaces how segment files are created. A test
can return a [`File`](../options.go) whose `Write` or `Sync` fails on
command to play a full disk, and move its clock past the retry wait,
without sleeping.
