---
title: Voice activity detection
weight: 30
summary: "How the energy-based detector in audio/vad decides what is speech, its settings and defaults, the events it emits, and its limits."
---

`audio/vad` cuts a continuous stream into utterances, for example to send
each one to a batch transcription endpoint, or to notice that someone started
talking over a playing reply.

```go
d := vad.New(vad.Config{Rate: 16000})
for _, e := range d.Push(samples) { // any size; 20 ms frames inside
    switch e.Kind {
    case vad.Start:
        // speech began: no samples yet; handy for barge-in
    case vad.End:
        // e.Samples is the whole utterance; e.Truncated if cut by Max
    }
}
tail := d.Flush() // at the end of the stream: the unfinished utterance
```

## How it decides

- Audio is analysed in 20 ms frames. A frame is *voiced* when its RMS level
  exceeds the larger of `Level` and three times a tracked noise floor. The
  floor follows quieter levels quickly and louder ones slowly while idle,
  and is frozen during speech, so noise that rises gradually from below `Level`
  raises the bar instead of triggering. Steady noise already above the bar
  counts as speech and is only cut at `Max`.
- Speech *starts* after `MinSpeech` of consecutive voiced audio. Shorter
  bursts, such as clicks, are ignored.
- It *ends* after `Silence` without voiced frames, or when the utterance
  reaches `Max` (then `Truncated` is set and, if the speech goes on, a new
  utterance starts after `MinSpeech` again).
- The utterance includes `Preroll` of audio before the start and `Trail` of
  silence after the last voiced frame.

## Settings

Zero fields take the default.

| Field | Default | Meaning |
| ----- | ------- | ------- |
| `Rate` | 16000 | sample rate of the pushed audio |
| `Level` | 0.02 | minimum RMS level (0 to 1) of voiced audio |
| `Silence` | 700 ms | unvoiced time that ends an utterance |
| `MinSpeech` | 200 ms | voiced time that starts one |
| `Max` | 30 s | longest utterance |
| `Preroll` | 300 ms | audio kept before the start |
| `Trail` | 200 ms | silence kept after the end (at most `Silence`) |

## Limits

This is an energy detector: it cannot tell speech from other loud sounds,
and very quiet speakers need a lower `Level`. Use a model-based detector
where that matters. A Detector is not safe for concurrent use; use one per
stream. Tests can drive it with synthetic tones and noise because it needs
no clock: time is the number of samples pushed.
