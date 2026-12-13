# audio

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/audio.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/audio)

Mono 16-bit PCM audio: WAV, resampling, chunking, metering and energy voice activity detection.

Plain types for the audio that speech providers exchange: a `PCM` value
with resampling, RMS level and byte conversion; WAV reading and writing; a
`Chunker` that cuts audio into fixed frames at a target rate; a `Meter`
for billable seconds; and, in `audio/vad`, a small voice activity detector.
Standard library only. It does no capture, playback or codecs beyond WAV.

## Install

```sh
go get github.com/aurimasniekis/go-x/audio@latest
```

## Usage

Prepare provider audio for a streaming recognizer:

```go
pcm := audio.FromBytes(24000, raw)          // little-endian s16 at 24 kHz
chunker := audio.NewChunker(16000, 100*time.Millisecond)
for _, frame := range chunker.Push(pcm) {   // resampled, 100 ms each
    send(audio.PCM{Rate: 16000, Samples: frame}.Bytes())
}
```

Cut a continuous stream into utterances:

```go
d := vad.New(vad.Config{Rate: 16000})
for _, e := range d.Push(samples) {
    if e.Kind == vad.End {
        transcribe(audio.PCM{Rate: 16000, Samples: e.Samples}.WAV())
    }
}
```

## Guides

- [PCM, WAV and resampling](docs/pcm-and-wav.md)
- [Streaming chunks and metering](docs/streaming.md)
- [Voice activity detection](docs/vad.md)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
