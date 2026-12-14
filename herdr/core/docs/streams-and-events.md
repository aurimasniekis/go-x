---
title: Attach streams, events and the View
weight: 30
summary: "Stream a terminal's raw output and type into it; follow terminals and documents as events and keep a current list with a View."
---

Two kinds of long-lived channel share a Client's connection with its
calls: **attach streams** (`Client.Attach`, one terminal's raw bytes
both ways) and **subscriptions** (`Client.Subscribe`, changes to many
terminals and documents as events). Both have flow control: the core
never runs more than a window ahead of your reader, and credit is
returned as you read, so a slow reader slows the core's sending
instead of losing data or growing memory.

A core that ignores the window and sends more than about 8 MiB past it
does not block the reader or grow memory further: the stream drops its
queued output, tells the core to close it, and `Next` returns an error
matching `ErrProtocol`. Treat that as the stream's end and attach again;
the new attach starts with a repaint.

## Attaching to a terminal

```go
s, err := c.Attach(ctx, core.AttachRequest{Terminal: "review", Cols: 120, Rows: 40})
if err != nil {
    return err
}
defer s.Close()

go func() { _, _ = io.Copy(s, os.Stdin) }() // keystrokes in
if _, err := io.Copy(os.Stdout, s); err != nil { // output out
    return err
}
if end, ok := s.End(); ok {
    fmt.Println("terminal ended:", end.Reason)
}
```

A `Stream` is an `io.ReadWriter`. The first thing it delivers is a
paint of the current screen (plus `History` lines of scrollback, on the
main screen only), the latest status report and the title, then live
output. `Write` types into the terminal. For an interactive session, put
your own terminal into raw mode first (for example with
`golang.org/x/term`) so keys such as `ctrl+c` reach the program instead
of your process.

`AttachRequest` fields:

| Field | Meaning |
| ----- | ------- |
| `Cols`, `Rows` | Your size in cells, 1 to 65535; out of range fails with `ErrInvalid` before sending. |
| `History` | Scrollback lines to paint first. |
| `Observe` | Watch only: you never type, resize or take control. Input from an observer is ignored by the core. |
| `Resumed` | Join passively: with no leader, take control only if the grid matches or was never set. |
| `Display` | Your colors (`"#rrggbb"`) and cell size, used to answer the program's display queries. |
| `ResizeNotifications` | For observers: receive a resize notice before replacement paints. |
| `SizeControl` | Experimental: ordered size-control notices, with who leads. |

`ResizeNotifications` and `SizeControl` are only requested when the
core lists the matching feature; `Stream.Negotiated` says what the whole
path to the terminal confirmed. `Stream.Terminal` is the terminal's
record when the stream opened.

### Who controls the size

Several viewers may attach to one terminal, but the grid has one size.
An active attach, typing, `Resize` or `Focus(true)` claims control of
the grid; `Observe` never does. `Resize(cols, rows)` resizes and claims
control (sizes outside 1 to 65535 fail with `ErrInvalid`). `SetFacts`
sends your display facts and, with size control, a preferred grid the
core applies while you lead, without claiming control.

### Reading chunk by chunk

`Read` skips size notices, which is right for logging or piping.
Something that renders the screen must apply a size change before the
output that follows it, so read with `Next` instead:

```go
for {
    ch, err := s.Next(ctx)
    if errors.Is(err, io.EOF) {
        break // the core ended the stream: see s.End()
    }
    if err != nil {
        return err
    }
    switch ch.Kind {
    case core.ChunkOutput:
        emulator.Write(ch.Data)
    case core.ChunkResize:
        emulator.Resize(ch.Size.Cols, ch.Size.Rows)
    case core.ChunkSizeControl:
        emulator.Resize(ch.Size.Cols, ch.Size.Rows)
        leading = ch.Leader
    }
}
```

A Stream takes **one reader** (`Next` or `Read`, never both at once)
and any number of concurrent writers.

### Repaints and gaps

Some output does not continue what came before but replaces the whole
screen: the first paint, and a replacement paint. `Next` sets
`Chunk.Repaint` on the first chunk of such output (a paint may span
several chunks):

- the first output of the stream, always;
- the first output after a `ChunkResize`.

The core sends `ChunkResize` only to viewers that asked for
`ResizeNotifications` (observers), and then before **every**
replacement paint: after the grid changed, and when it drops the
backlog of a reader that fell more than 4 MiB behind and paints the
screen afresh. So a recorder that attaches with `Observe` and
`ResizeNotifications` (and checks `Negotiated().ResizeNotifications`)
learns exactly where output was skipped: write a gap marker when
`Repaint` is set. herdr-core does not mark a catch-up repaint on the
wire in any other way, so for other viewers it arrives as plain output
with `Repaint` false.

### Answering the program's queries

Programs ask the terminal things (cursor position, colors). If you run
a terminal emulator that answers them, send the answers with
`WriteAutomatic`, which the core does not count as human activity (a
person's typing is what `Send` politely waits for). It returns
`ErrUnsupported` unless `Negotiated().AutomaticInput` is true; fall back
to `Write` then.

### How a stream ends

| `Next` / `Read` returns | Meaning |
| ----------------------- | ------- |
| `io.EOF` | The core ended the stream. `End` returns why: the program's `Reason` with `ExitCode` or `Signal`, or a stream reason such as `size_control_lost`. |
| `ErrClosed` | You called `Close`. |
| wraps `ErrConnectionLost` | The connection to the core ended. |
| the context's error, wrapped | `ctx` of `Next` ended; the stream is still open. |

Writing to a stream the core ended (`Write`, `WriteAutomatic`,
`Resize`, `Focus`, `SetFacts`) fails with `ErrStreamEnded`, which also
matches `io.ErrClosedPipe`; after your own `Close` they fail with
`ErrClosed`. Attach again for a new stream.

`Close` detaches: the core discards queued output and **the terminal
keeps running**. `Read` has no context; to stop a blocked `Read`, close
the stream (or the Client) from another goroutine. A reader that falls
more than 4 MiB behind gets a fresh repaint rather than the backlog (see
[Repaints and gaps](#repaints-and-gaps)). A
kept terminal whose program is lost ends its streams; attach again after
its `restarted` event.

## Subscribing to events

```go
sub, err := c.Subscribe(ctx, core.SubscribeRequest{Labels: map[string]string{"role": "review"}})
if err != nil {
    return err
}
defer sub.Close()

view := core.NewView(sub.Snapshot())
for ev, err := range sub.All(ctx) {
    if err != nil {
        return err // ErrConnectionLost, ErrProtocol or ctx's error
    }
    if !view.Apply(ev) {
        continue
    }
    for _, t := range view.Terminals() {
        fmt.Println(t.Address, t.State, t.Status)
    }
}
```

A subscription starts with a **snapshot** (the matching terminals and a
sequence number) and then delivers every change after it, in order. The
filter in `SubscribeRequest`:

- zero value: every terminal and every document;
- `Terminal`: one terminal; `ChildrenOf`: the children of one terminal;
  `Labels`: terminals carrying all of these labels;
- `Docs`: documents by name, or by prefix ending in `*`. Naming
  documents alone hears documents only, with an empty snapshot; with a
  terminal filter and no `Docs`, no documents are heard.

Subscribe **before** you read what you watch. Changes made while you
were not subscribed are not replayed, and the snapshot holds terminals
only: read documents after subscribing, so no change falls between the
read and the first event.

### Events

`Event.Type` says what happened, and exactly one typed field is set for
it; `Data` always holds the raw JSON, so types this package does not
know yet pass through.

| Type | Field | Meaning |
| ---- | ----- | ------- |
| `created` | `Record` | A terminal was created, or reappeared when its machine's line came back. |
| `restarted` | `Record` | A kept terminal got its new shell; attach again. |
| `lost` | `End` | A kept terminal's program was lost; it stays live and waits for a new shell. |
| `finished` | `End` | The program ended for good. |
| `removed` | none | The terminal was removed. |
| `status` | `Status` | The program's OSC 7501 records changed. |
| `turn` | `Turn` | A turn ended, with the status it ended on. |
| `title`, `size`, `labels`, `keep` | `Title`, `Size`, `Labels`, `Keep` | That field changed. `labels` also carries `Record` when the terminal newly matches your label filter. |
| `foreground` | `Foreground` | What runs in the terminal changed; nil when nothing does. |
| `doc` | `Doc` | A document's new name and version (no value). `Machine` names the added machine it changed on, if not here. |
| `heartbeat` | none | Every 15 seconds without other events, with the current `Seq`. |
| `missed` | `Missed` | You fell behind: a fresh snapshot replaces the events you missed. |

`Seq` rises by one per event. It restarts with each core process, so
after reconnecting, start again from a new snapshot.

A doc event carries no value; read it with `GetDoc(ctx, ev.Doc.Name,
ev.Machine)`. After `missed`, read the documents you follow again too,
since their changes were skipped as well.

### Reading and closing

`Next` returns one event; `All` ranges until the stream ends, ending
quietly on `io.EOF` and yielding any other error once. Errors are as for
streams: `ErrClosed` after `Close`, a wrapped `ErrConnectionLost` when
the connection ends, a wrapped `ErrProtocol` for a line that breaks the
protocol, or the context's error. A Subscription takes **one reader**,
plus `Close` from any goroutine.

## Keeping a current list: View

A `View` applies events to a snapshot by herdr-core's rules, so you do
not have to:

- `missed` replaces the view with its snapshot;
- events with a `Seq` not above the view's are dropped (already in the
  snapshot), as are heartbeats and doc events;
- `created` and `restarted` add or replace the record, `removed` drops
  it;
- `lost` keeps the terminal live and clears its pid and foreground;
  `finished` marks it finished; both set how it ended;
- `labels` replaces the labels and drops a terminal that no longer
  matches the view's label filter (taken from the snapshot, so build the
  view from the same subscription's `Snapshot`).

`Apply` reports whether the view changed. `Terminals` returns them in
the order they entered the view, `Terminal(address)` one of them, `Len`
the count and `Seq` the sequence number the view is current to.

A View is **not safe for concurrent use**: keep it in the goroutine
that reads the subscription, and hand out copies. The terminals it
returns share maps, slices and pointers with the view; copy them before
changing them.

### A watcher that survives restarts

The connection can end (the core restarted, the SSH line dropped), and
there is no automatic reconnect. Treat a new connection as a new
beginning: subscribe, build a new View, carry on.

```go
func watch(ctx context.Context, labels map[string]string, onChange func([]core.Terminal)) error {
    for ctx.Err() == nil {
        c, err := core.Dial(ctx)
        if err != nil {
            time.Sleep(2 * time.Second)
            continue
        }
        err = func() error {
            defer c.Close()
            sub, err := c.Subscribe(ctx, core.SubscribeRequest{Labels: labels})
            if err != nil {
                return err
            }
            view := core.NewView(sub.Snapshot())
            onChange(view.Terminals())
            for ev, err := range sub.All(ctx) {
                if err != nil {
                    return err
                }
                if view.Apply(ev) {
                    onChange(view.Terminals())
                }
            }
            return nil
        }()
        if errors.Is(err, core.ErrConnectionLost) {
            continue // the core went away: dial again
        }
        if err != nil && ctx.Err() == nil {
            return err
        }
    }
    return ctx.Err()
}
```

See the [`Subscribe`, `Attach` and `Stream.Next`
examples](examples.md) for runnable versions, and
[status reports](status-reports.md) for what drives `status` and `turn`
events.
