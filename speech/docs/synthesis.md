---
title: Synthesize speech
weight: 20
summary: "Speak whole texts or streamed model output: SynthesisStream, Splitter, Speakable, filling a Take and playing takes through a Pacer, including barge-in."
---

## Whole lines

`Synthesizer.Synthesize(ctx, text)` returns a `*Line`: the `Text`, the
`Audio` (a `audio.PCM`) and, when the provider reports it, per-character
`Align` timing for subtitles and lip sync. Wrap a finished line with
`speech.Whole` to play it through the same pacer as a streamed one.

## Streaming

`StreamSynthesizer.SynthesizeStream(ctx)` opens a `SynthesisStream`: write
text with `Write`, finish with `CloseSend`, read audio from `Chunks`. Audio
starts before the text is complete, which is what makes a spoken answer
start a fraction of a second after the first model token. Alignment times in
a chunk are offsets from the start of the stream, never from the start of a
message; providers whose wire format times each message separately offset
them.

## Text for speaking

- `Splitter` cuts streamed text into sentences as they complete. It knows
  decimals (`3.5`), common abbreviations (`Dr.`, `e.g.`), initials, closing
  quotes and ellipses, always splits at line breaks, and merges very short
  sentences with the next (`WithMinLength`). `WithFirstClause` lets the first
  piece end at a comma so speech starts sooner. Call `Flush` at the end.
- `Speakable` replaces web addresses ("the link"), strips Markdown and drops
  code blocks. `StripTags` removes `[laughs]`-style audio tags for models that
  do not understand them. `Blank` detects filler such as `(silence)`.

## Takes and the pacer

A `Take` is a line whose audio is still arriving. One goroutine fills it, any
number of readers (a speaker, a subtitle view, a recorder) follow at their
own pace with `Read(pos, dst)` and wait with `Changed()`:

```go
take := speech.NewTake(24000)
go func() {
    defer stream.Close()
    _ = speech.Fill(ctx, take, stream) // ends the take, even on failure
}()
take.AppendText(text)
_ = stream.Write(ctx, text)
_ = stream.CloseSend(ctx)

line, err := take.Finished(ctx) // the whole line, when it is complete
```

`Take.Stop()` cuts a take short: the take ends with `ErrStopped` and `Fill`
is cancelled.

A `Pacer` plays queued takes through a sink with fixed frames at fixed
times, such as an audio device or a call. It has no goroutine and no clock:
the sink's ticker calls `Next` once per frame and gets exactly one frame at
the sink's rate (silence when nothing plays) and the takes that finished.

```go
pacer := speech.NewPacer(48000, 10*time.Millisecond)
pacer.Push("answer-1", take)
// every 10 ms:
frame, ended := pacer.Next()
sink.Write(frame)
for _, p := range ended { markSpoken(p.ID, p.Err) }
// barge-in:
for _, id := range pacer.Stop() { markInterrupted(id) }
```

A take that was not yet audible when its turn came waits until it holds
`WithPrebuffer` of audio (200 ms by default); one that runs dry while playing
yields silence and counts in `Gaps()`.

Turn-taking policy (deciding whether talking over the voice is a real
interruption, holding hesitant fragments) is deliberately not here: it
belongs to the application.
