---
title: Dialogs, recording and takeover
weight: 30
summary: "Watch for dialogs and answer only the ones you opt in to, record the terminal with sequence numbers, fan records out live, hold the size and take over."
---

## Dialogs

```go
err := s.Watch(ctx,
    interactive.WatchContext(dialog.Context{Version: "2.1.336", Dirs: []string{workDir}}),
    interactive.WatchAutoAnswer(dialog.IDThemePicker),
    interactive.OnDialog(func(r dialog.Result) { log.Println(r.Kind, r.ID, r.Choice) }),
)
```

Watch reads the screen at `WatchInterval` (default the client's poll
interval), classifies it with claude/dialog, and calls `OnDialog` once for each
dialog that appears (answering it once while it stays, even if other lines of
the screen change). `WatchContext` needs the `Version`: every default
registry entry is bound to a version range, so without it nothing is
recognized or answered; the terminal's working directory is always added to
`Dirs`. Without `WatchAutoAnswer` it only classifies. Permission
prompts, login and anything unknown are never answered. It returns nil when the
terminal finishes. Use `WatchRegistry` for your own entries.

## Recording

```go
w, err := recording.Open(dir) // zstd by default
var hub recording.Hub
err = s.Record(ctx, w, interactive.RecordTo(&hub, "dev"))
```

`Record` attaches as an observer and writes an `open` record with the grid,
`o` records with the output, `size` records and `gap` records, then `close`
with the exit code when the program ends. Gaps are written for a replacement
paint the core sends a reader that fell behind (`repaint`) and after a lost
stream (`reattach`; the stream is attached again, up to `RecordReattach`
failures in a row). The writer stays yours to close. Disk errors never stop
the recording (see `recording.Writer.Add`).

Live viewers subscribe to the hub: `hub.Subscribe("dev", 0)`. A viewer that
lags catches up from the stored records; WebSocket or HTTP transports stay in
your application. Export with `recording.ExportAsciicast`.

## Observe, take over, hold the size

- `Observe(ctx, cols, rows)`: a read-only stream.
- `Takeover(ctx)`: an interactive stream at the terminal's current size;
  what you write is typed. Close it to hand the session back.
- `HoldSize(ctx, size)`: resizes and keeps a leading viewer attached until
  `release()`, so the program keeps drawing at that size. The core gives the
  grid to whoever attaches, types, resizes or focuses last, so the hold ends
  silently when a person attaches; follow `Events` (`EventSize`) to notice.
  A size with a zero side is `ErrInvalid`.
