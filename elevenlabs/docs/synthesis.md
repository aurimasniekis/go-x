---
title: Streaming synthesis
weight: 10
summary: "Pick a model, stream text in, place alignment on one clock, and understand audio tags and keep-alive."
---

`SynthesizeStream` picks the wire API from the model:

| Model | API | Audio tags | Alignment times |
| ----- | --- | ---------- | --------------- |
| `eleven_v4_turbo` (default), `eleven_v4`, `eleven_v3*` | Text to Dialogue WebSocket | passed through | from each message's own start |
| `eleven_flash_v2_5`, `eleven_multilingual_v2`, others | Text to Speech WebSocket (auto mode) | stripped | per returned chunk (the vendor reference), or from the start of the stream |

Either way `Chunk.Align` is measured from the start of the stream's audio:
the provider's per-message times are placed after the audio that came before
the message, so a `speech.Take` and a `speech.Pacer` see one continuous clock.
On the Text to Speech socket a message whose times restart before the end of
what was placed (per-chunk times) is placed after it, and times that already
run on from the stream's start are kept, so times never decrease.

```go
c, _ := elevenlabs.New(key, elevenlabs.WithVoice(id), elevenlabs.WithModel("eleven_flash_v2_5"))
s, _ := c.SynthesizeStream(ctx)
```

## Connecting

The call returns at once and the handshake runs in the background, so it
overlaps whatever the caller does before its first text. A rejected key or
exhausted quota therefore comes from the first `Write`, `CloseSend` or
`Chunks`, as a `*speech.ProviderError`. A TTS fallback therefore has to
switch on the first `Write` or `Chunks` error, not on the error of
`SynthesizeStream`. A canceled context ends `Chunks` with its error, never
with a silent end, so a truncated take is not mistaken for a complete one.

## Text and tags

Write any pieces; a tag split over two writes (`"[lau"`, `"ghs]"`) is held
back until complete when the model cannot speak tags. The dialogue models
wait for about 40 characters or 8 words before speaking, so very short texts
start only at `CloseSend`. `CloseSend` flushes the stream; `Chunks` then ends
after the last audio.

## Audio and voice settings

The output is 16-bit mono PCM at `WithOutputRate` (8000, 16000, 22050, 24000,
44100 or 48000 Hz). `WithVoiceSettings` (stability, similarity, style, speed)
applies to the Text to Speech API; the dialogue models do not take it.

## Keep-alive

An idle stream sends a keep-alive message every `WithKeepAlive` (10 s by
default) so a long pause between sentences does not close the socket; zero
disables it.

## Usage

`WithUsage` receives the characters of text sent, as `speech.Usage` with
`ServiceTTS`.
