---
title: Streaming chunks and metering
weight: 20
summary: "Cutting audio of any rate into fixed frames for streaming APIs with Chunker, and counting billable audio seconds with Meter."
---

## Chunker

Streaming recognition APIs want audio of one rate in frames of a steady size
(often 100 ms), while sources hand you whatever they have. A `Chunker`
bridges the two:

```go
c := audio.NewChunker(16000, 100*time.Millisecond)
for pcm := range source { // any rate, any size
    for _, frame := range c.Push(pcm) {
        if err := send(frame); err != nil {
            return err
        }
    }
}
if rest := c.Rest(); len(rest) > 0 {
    // the last, shorter piece: send it with the end-of-audio marker
}
```

- Frames are separate slices; keep or modify them freely.
- A non-positive rate or frame takes the documented default (16 kHz,
  100 ms).
- Each push is resampled on its own. The interpolation restarts at push
  boundaries, which is inaudible for speech; when the source already has the
  target rate nothing is resampled.
- `Rest` empties the chunker, so reuse it for the next stream.
- A Chunker is not safe for concurrent use; give each stream its own.

## Meter

Streaming recognition is billed by audio seconds. Add what you send and
report it:

```go
var m audio.Meter
m.Add(pcm)            // from any goroutine
used := m.Take()      // duration since the last Take; resets
```

The zero value is ready to use and a Meter is safe for concurrent use.
