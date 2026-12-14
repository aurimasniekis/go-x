# speech

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/speech.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/speech)

Provider-neutral streaming speech recognition and synthesis: stream interfaces, resilient fallback, takes, pacing, text helpers and test fakes.

Speech providers differ in their wire protocols but not in what applications
need from them. This module is that common layer: `Recognizer` and
`RecognitionStream` for live speech to text, `StreamSynthesizer` and
`SynthesisStream` for text to speech, streams as `iter.Seq2` with
backpressure, one error vocabulary, and the pieces that sit between a
provider and an application: `Resilient` (retry with backoff, fallback
provider, replay), `Segmented` (a batch transcriber made streaming), `Take`
and `Pacer` (play a line while it is still being synthesized), `Splitter` and
text helpers for streamed model output, usage metering and the `speechtest`
fakes. Providers implement the interfaces in their own modules. The module
depends on `audio`, `backoff` and `clock` and on nothing else.

## Install

```sh
go get github.com/aurimasniekis/go-x/speech@latest
```

## Usage

Recognize speech, falling back to a second provider when the first one fails:

```go
r, err := speech.NewResilient(primary,
    speech.WithFallback(fallback),
    speech.WithHealth(func(c speech.HealthChange) { log.Printf("%s healthy=%v", c.Provider, c.Healthy) }),
)
stream, err := r.Recognize(ctx)
defer stream.Close()

go func() { // the audio source; Write blocks when the provider is slow
    for pcm := range microphone {
        if err := stream.Write(ctx, pcm); err != nil { return }
    }
    stream.CloseSend(ctx)
}()
for ev, err := range stream.Events(ctx) {
    if err != nil { return err } // ErrExhausted (every provider failed) or the ctx error
    if ev.Kind == speech.Final { handle(ev.Text) }
}
```

Speak a streamed model reply sentence by sentence, with the audio of every
sentence starting while the previous one plays:

```go
split := speech.NewSplitter()
for delta := range modelOutput {
    for _, sentence := range split.Push(delta) {
        take := speech.NewTake(24000)
        go speakInto(ctx, take, speech.Speakable(sentence)) // StreamSynthesizer + speech.Fill
        pacer.Push(id, take)
    }
}
```

`pacer.Next()` is called by the audio sink's 10 ms ticker and returns one
frame; `pacer.Stop()` cuts everything off for barge-in.

## Guides

- [Recognize speech](docs/recognition.md): streams, events, backpressure, Resilient, Segmented
- [Synthesize speech](docs/synthesis.md): streaming synthesis, Splitter, Take and Pacer
- [Errors](docs/errors.md): the error vocabulary and how retries use it
- [Write a provider and test without a network](docs/providers.md): implementing the interfaces, speechtest, the conformance suites

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
