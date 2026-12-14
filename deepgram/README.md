# deepgram

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/deepgram.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/deepgram)

Deepgram provider for [speech](../speech/README.md): it implements the `speech` interfaces (`Recognizer`, `Transcriber`) over WebSocket and HTTP, in pure Go (no cgo).

- **Live recognition** over `wss://api.deepgram.com/v1/listen` (`nova-3` by default): interim results become partials, an utterance ends with `speech_final` or `UtteranceEnd` and becomes a final with word timing, `SpeechStarted` is reported for barge-in.
- **Clean end**: `CloseSend` sends the rest of the audio, `Finalize` and `CloseStream`, and the stream ends with the server's `Metadata` message. If the server goes quiet for the flush timeout, the segments it had finalized are still delivered before the error. `KeepAlive` messages hold a quiet socket open.
- **Batch transcription** with `POST /v1/listen` (WAV upload), which also makes streaming possible with `speech.NewSegmented` and a voice activity detector.
- **Usage** in seconds, a redacted API key, no redirects, and errors that map onto the `speech` vocabulary so `speech.Resilient` retries and falls back correctly.

## Install

```sh
go get github.com/aurimasniekis/go-x/deepgram@latest
```

## Usage

Recognition with a fallback provider; the client is a `speech.Recognizer`:

```go
c, err := deepgram.New(os.Getenv("DEEPGRAM_API_KEY"),
    deepgram.WithLanguage("en"),
    deepgram.WithSampleRate(16000)) // default model: nova-3
if err != nil { return err }

r, err := speech.NewResilient(c, speech.WithFallback(other), speech.WithReplay(true))
if err != nil { return err }
stream, err := r.Recognize(ctx)
if err != nil { return err }
defer stream.Close()

go func() {
    for pcm := range microphone { // audio of any sample rate
        if stream.Write(ctx, pcm) != nil { return }
    }
    _ = stream.CloseSend(ctx) // flush: the last final arrives, then Events ends
}()
for ev, err := range stream.Events(ctx) {
    if err != nil { return err }
    fmt.Println(ev.Kind, ev.Text) // speech_started, partial, final
}
```

A recording in one request:

```go
tr, err := c.Transcribe(ctx, pcm) // tr.Text, tr.Words, tr.Language
```

The client never follows HTTP redirects (the API key would go to the other host); a 3xx is an error.

## Guides

- [Recognition](docs/recognition.md): live messages, utterances, the end of a stream and batch transcription.
- [Errors, secrets and testing](docs/errors.md): the error mapping, key hygiene and testing against a fake server.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
