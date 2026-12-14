# elevenlabs

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/elevenlabs.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/elevenlabs)

ElevenLabs provider for [speech](../speech/README.md): it implements the `speech` interfaces (`StreamSynthesizer`, `Synthesizer`, `Recognizer`, `Transcriber`) over HTTP and WebSocket, in pure Go (no cgo).

- **Streaming text to speech** with character alignment: the Text to Dialogue WebSocket for `eleven_v4_turbo` (default), `eleven_v4` and `eleven_v3*` (audio tags such as `[laughs]` pass through), the Text to Speech WebSocket for `eleven_flash_v2_5` and `eleven_multilingual_v2` (tags are stripped).
- **Whole-line synthesis** with timestamps, and **batch transcription** with Scribe.
- **Realtime recognition** with Scribe (`scribe_v3_live`): partials, finals, turn prediction, VAD or manual commits.
- **Voice listing** for a settings page, **usage** reporting, and errors that map onto the `speech` vocabulary so `speech.Resilient` retries and falls back correctly.

## Install

```sh
go get github.com/aurimasniekis/go-x/elevenlabs@latest
```

## Usage

Speak a reply while the language model is still writing it. `SynthesizeStream` returns at once and connects in the background; `speech.Fill` collects the audio into a `speech.Take` that a `speech.Pacer` can play:

```go
c, err := elevenlabs.New(os.Getenv("ELEVENLABS_API_KEY"),
    elevenlabs.WithVoice(voiceID),
    elevenlabs.WithOutputRate(48000)) // default model: eleven_v4_turbo
if err != nil { return err }

stream, err := c.SynthesizeStream(ctx)
if err != nil { return err }
defer stream.Close()

take := speech.NewTake(48000)
go func() {
    for piece := range llmText { // pieces of the reply
        if stream.Write(ctx, piece) != nil { return }
    }
    _ = stream.CloseSend(ctx)
}()
if err := speech.Fill(ctx, take, stream); err != nil { return err }
```

Recognition with a fallback provider; the client is a `speech.Recognizer`:

```go
r, err := speech.NewResilient(c, speech.WithFallback(other), speech.WithReplay(true))
if err != nil { return err }
stream, err := r.Recognize(ctx)
// stream.Write(ctx, pcm) ...; for ev, err := range stream.Events(ctx) { ... }
```

Recognition falls back through `speech.Resilient`; synthesis has no such wrapper, and `SynthesizeStream` returns at once while the handshake runs in the background, so a TTS fallback switches on the first `Write` or `Chunks` error (a bad key or quota shows there), not on the error of `SynthesizeStream`.

The client never follows HTTP redirects (the API key would go to the other host); a 3xx is an error.

The server speaks after about 40 characters or 8 words of text on the v3 and v4 models, and Scribe starts transcribing after about 2 seconds of audio.

## Guides

- [Streaming synthesis](docs/synthesis.md): models, alignment, tags and keep-alive.
- [Recognition](docs/recognition.md): Scribe realtime, commit strategies and normal session ends.
- [Errors, secrets and testing](docs/errors.md): the error mapping, key hygiene and testing against a fake server.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
