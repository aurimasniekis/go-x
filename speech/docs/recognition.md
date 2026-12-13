---
title: Recognize speech
weight: 10
summary: "How a recognition stream works: writing audio with backpressure, reading events, coalesced partials, and wrapping providers with Resilient or Segmented."
---

## The stream contract

`Recognizer.Recognize(ctx)` opens a `RecognitionStream`. Three methods
drive it:

- `Write(ctx, pcm)` sends audio at **any sample rate**; the provider
  converts it. It blocks until the provider has accepted the audio, so a
  slow network slows the producer instead of growing memory. Cancel `ctx`
  to give up on a blocked write.
- `CloseSend(ctx)` says the audio is over. The provider flushes what it
  holds and the remaining finals still arrive on `Events`.
- `Events(ctx)` is an `iter.Seq2[Event, error]`. It ends when the provider
  has finished, or yields one error and ends. Call it once per stream.

`Write` and `CloseSend` come from one goroutine at a time; `Events` is read
concurrently by one consumer; `Close` is safe from anywhere and idempotent.

## Events

| Kind | Meaning |
| ---- | ------- |
| `SpeechStarted` | the provider heard speech begin (use it for barge-in) |
| `Partial` | unstable text of the utterance in progress; replaces the previous partial |
| `Final` | a finished utterance: a turn |

A `Final` may carry `Words` with timing and speaker, and `Language`. When
the consumer is slower than the provider, partials are **coalesced**: only
the newest is kept. Finals are never dropped; if a consumer stops reading
completely, the stream stops reading the provider.

## Resilient: retry, fallback, replay

`NewResilient(primary, opts...)` returns a `Recognizer` that hides provider
failures:

```go
r, err := speech.NewResilient(elevenlabsRecognizer,
    speech.WithFallback(deepgramRecognizer),
    speech.WithRetries(5),                       // default
    speech.WithBackoff(backoff.Policy{Base: time.Second, Max: 8 * time.Second, Factor: 2}), // default: 1, 2, 4, 8 s
    speech.WithClock(clk),                       // clock.Clock; tests use *clock.Fake
    speech.WithHealth(onHealth),
    speech.WithUsage(onUsage),
)
```

- The provider is opened **lazily**, when the first audio is written.
- A temporary error (`IsTemporary`) is retried after the backoff delay. Audio
  written during the wait is dropped (live speech is not worth replaying).
  Any transcript after a failure counts as recovery and resets the count.
- After `WithRetries` failures in a row, or at once for a fatal error, the
  stream switches to the fallback. When that fails too, `Events` yields an
  error wrapping `ErrExhausted` (and the last cause, so
  `errors.Is(err, speech.ErrUnauthorized)` still works), and `Write` returns
  it from then on.
- `ErrSessionEnded` (a provider time limit, long silence) is not a failure:
  the next audio reconnects, uncounted and invisible.
- `WithReplay(true)` is for **recordings** such as voice notes: the audio
  written since the last final is kept (up to `WithReplayLimit`, five minutes
  by default) and replayed into every provider the stream opens, so the
  fallback hears the whole clip.
- `WithHealth` reports provider failures and recoveries once per change.
  `WithUsage` reports the seconds of audio sent (`Usage` with `ServiceSTT`) after
  every final and at the end, for cost metering.
- Blank transcripts (`...`, `(silence)`, `[music]`) are dropped.

Every stream starts on the primary again; a `Resilient` keeps no state
between streams and is safe for concurrent use.

## Segmented: a batch transcriber as a stream

Some services only transcribe whole recordings. `speech.Segmented(t, cfg)`
cuts the incoming audio into utterances with the voice activity detector of
`audio/vad` and sends each one to the `Transcriber`. It emits
`SpeechStarted` when speech begins and one `Final` per utterance; it never
emits partials. A transcription error ends the stream, so wrap it in
`Resilient` to retry or fall back.
