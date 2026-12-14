# openaistt

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/openaistt.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/openaistt)

Speech to text for any OpenAI-compatible `POST /audio/transcriptions` API as a [speech](../speech/README.md) `Transcriber`, in pure Go (no cgo). It works with OpenAI (`gpt-4o-transcribe`, `whisper-1`), Groq, a local whisper.cpp server and anything else that speaks the same protocol.

- **Batch transcription** of a recording, uploaded as a mono WAV file, with optional word timing.
- **Streaming** by wrapping the client in `speech.Segmented` and a voice activity detector (`audio/vad`): every utterance is uploaded on its own and arrives as a final event, behind `speech.NewResilient` for retries and a fallback provider.
- **Configurable** base URL, path, model, language, prompt and provider name; usage in seconds; errors that map onto the `speech` vocabulary; the API key never in output.

## Install

```sh
go get github.com/aurimasniekis/go-x/openaistt@latest
```

## Usage

```go
c, err := openaistt.New(os.Getenv("OPENAI_API_KEY"), openaistt.WithLanguage("en"))
if err != nil { return err }

tr, err := c.Transcribe(ctx, pcm) // audio.PCM at any sample rate
fmt.Println(tr.Text)
```

Live recognition with a fallback:

```go
groq, _ := openaistt.New(groqKey,
    openaistt.WithBaseURL("https://api.groq.com/openai/v1"),
    openaistt.WithModel("whisper-large-v3-turbo"),
    openaistt.WithName("groq"))
primary := speech.Segmented(c, vad.Config{})
r, err := speech.NewResilient(primary, speech.WithFallback(speech.Segmented(groq, vad.Config{})))
if err != nil { return err }
stream, err := r.Recognize(ctx)
// stream.Write(ctx, pcm) ...; for ev, err := range stream.Events(ctx) { ... }
```

The client never follows HTTP redirects (the API key would go to the other host); a 3xx is an error. A recording whose WAV exceeds 25 MiB fails before any request; cut long audio with `speech.Segmented`.

## Guides

- [Providers, errors and testing](docs/providers.md): base URLs for OpenAI, Groq and whisper.cpp, how failures map onto the speech errors, and how to test against a fake server.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
