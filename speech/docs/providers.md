---
title: Write a provider and test without a network
weight: 40
summary: "Implement Recognizer and StreamSynthesizer for a vendor, map its errors, and test with scripted speechtest fakes and the conformance suites."
---

A provider module imports `speech` and implements the interfaces; it needs
no cooperation from this module.

## Implementing a recognizer

- `Name()` identifies the provider in health reports and usage. Never put
  credentials or URLs that carry them in it.
- `Recognize(ctx)` connects (or defers connecting) and returns a stream
  whose background work ends when `ctx` is cancelled or `Close` is called.
- `Write` converts audio to the provider's format (`audio.Chunker` cuts and
  resamples; `audio.Meter` counts billable seconds) and blocks until the
  socket or a **bounded** queue accepts it. Do not use unbounded channels.
- `Events` yields from one reader goroutine's bounded buffer. Coalesce
  partials when the consumer lags; never drop finals. Yield exactly one error
  at the end for a failure, wrapped as `*ProviderError` with the right
  sentinel (`speech.ErrSessionEnded` for a normal server-side end).
- After `Close` or a terminal error, `Write` and `CloseSend` return an error
  wrapping `speech.ErrClosed` (or the terminal error); `Close` is
  idempotent.

Synthesis is the same shape: bound the queues, offset alignment so that all
`Char` times are measured from the start of the stream, and classify errors.

## Testing consumers

`speechtest.NewRecognizer(name, sessions...)` is a scripted recognizer. A
`Session` lists `Step`s: an `Event` or an `Err`, triggered after a number of
writes or at `CloseSend`. It records the audio it receives, so tests can check
what was replayed or dropped. Combine it with `clock.Fake` to test backoff
without sleeping:

```go
clk := clock.NewFake(time.Unix(0, 0))
r, _ := speech.NewResilient(primary, speech.WithClock(clk))
// ... write audio, then:
_ = clk.AwaitWaiters(ctx, 1) // the stream is waiting out a backoff
clk.Advance(time.Second)
```

`speechtest.Synthesizer` speaks a tone, a fixed duration per character, with
alignment, and can fail after a number of writes.

## Conformance suites

```go
func TestRecognizerContract(t *testing.T) {
    speechtest.Run(t, func(t *testing.T) speech.Recognizer {
        return newProviderAgainstFakeServer(t) // registers cleanup with t.Cleanup
    })
}

func TestSynthesizerContract(t *testing.T) {
    speechtest.RunSynthesizer(t, func(t *testing.T) speech.StreamSynthesizer {
        return newSynthesizerAgainstFakeServer(t)
    })
}
```

They check the parts of the contract that need no scripted audio: names,
idempotent `Close`, `ErrClosed` after `Close`, and iteration that ends on
`Close` and on context cancellation. Provider-specific behaviour (message
parsing, error classes, timing) belongs in the provider's own tests, with
hand-written fixtures and a local fake server: tests make no network calls.
