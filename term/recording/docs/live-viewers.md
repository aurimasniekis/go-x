---
title: Live viewers and late joiners
weight: 30
summary: "Fan records out with a Hub without slowing the recorder, catch a lagging viewer up from storage without gaps or repeats, and give a late viewer a tail it can draw with Tail and its prelude."
---

Two kinds of viewer watch a recording while it runs: one that was there
from the start and follows every record, and one that joins late and needs
to see the current screen first. A [`Hub`](../hub.go) serves the first,
[`Tail`](../tail.go) the second, and storage connects them.

## Fan-out with a Hub

The recorder publishes every record it adds; each viewer subscribes to a
recording by a name of your choice (a run or session ID):

```go
var hub recording.Hub // the zero value is ready

// recorder
rec, _ := w.Add(r)
hub.Publish(runID, rec)

// viewer
v := hub.Subscribe(runID, 0) // a queue of 512 records
defer v.Close()
for rec := range v.C {
    send(rec)
}
```

`Publish` copies each record's `Data` once, so the recorder may reuse its
read buffer; the viewers of a run share that copy and must not modify it.

`Publish` never waits. Each viewer has a bounded queue; when it is full
the viewer misses the record and is marked lagged, and the recorder carries
on. A slow network connection therefore costs that one viewer a catch-up,
never the recorded program its speed. `Hub.End(runID)` closes every
viewer's channel when the recording ends; `Viewer.Close` leaves on its own.

The Hub moves records in memory only. Sending them over WebSocket, HTTP
streaming or anything else is the application's job; so is deciding who
may subscribe.

## Joining without gaps or repeats

A viewer that wants everything combines storage and the Hub. The order
matters: subscribe first, so nothing published while you read storage is
lost.

```go
v := hub.Subscribe(runID, 0)
defer v.Close()

var last uint64
catchUp := func() error {
    _ = w.Flush() // readers see flushed records only
    _, err := recording.Scan(os.DirFS(dir), last, func(r recording.Record) error {
        last = r.Seq
        return send(r)
    })
    return err
}

if err := catchUp(); err != nil {
    return err
}
for r := range v.C {
    if v.TakeLagged() {
        if err := catchUp(); err != nil { // fills what the queue dropped
            return err
        }
    }
    if r.Seq <= last {
        continue // already sent from storage
    }
    last = r.Seq
    if err := send(r); err != nil {
        return err
    }
}
```

Call `TakeLagged` before reading storage: records dropped during the read
mark the viewer again, and the next round picks them up.

If the recorder and the viewers live in different processes, the
`w.Flush` above becomes whatever makes the recorder's latest records
readable there (a receiver's `Append` and `Flush`, see the writing
guide).

## Late joiners: Tail

A recording of a long session can be large, and replaying it from the
start to show the current screen is slow. `Tail` reads the recording once
and keeps only the records at its end whose size (output bytes, plus the
text of labels, reasons and meta) fits a budget. It decompresses the whole
recording on every call, so cache the result when many viewers join at once:

```go
tail, err := recording.Tail(os.DirFS(dir), 256<<10)
if err != nil {
    return err
}
resize(tail.Cols, tail.Rows)   // the size in effect where the tail starts
draw(tail.Prelude())           // restore modes the skipped output set
for _, r := range tail.Records {
    send(r)
}
last := tail.LastSeq           // continue live from here, as above
```

Starting halfway through a terminal stream has two problems, and `Tail`
solves both:

- **Modes.** A program that switched to the alternate screen, hid the
  cursor or turned on mouse reporting did so long before the tail starts.
  The output `Tail` skips passes through a
  [`ModeTracker`](../tail.go), and `TailResult.Prelude` returns the
  sequences that set the same DEC private modes on a fresh terminal:
  cursor keys, origin mode, autowrap, cursor visibility, the alternate
  screens, mouse modes and bracketed paste.
- **Cut sequences.** The first tail record may start in the middle of an
  escape sequence or a UTF-8 character. `Tail` cuts those bytes (and
  counts any mode they complete), so the viewer's terminal never sees half
  a sequence.

The tail is still output, not a screen: it draws correctly when the
budget reaches back to the program's last full repaint. Interactive
programs repaint often; a budget of a few hundred KiB is usually plenty,
and asking the program to repaint (a resize does it) helps when it is not.
A budget above `MaxTailBytes` (16 MiB) is capped.

`TailResult` also says what the skipped part held: `Skipped` bytes of
output, `SkippedGaps` gap records and whether a trunc record was among
them (`SkippedTrunc`).
