# oggopus

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/oggopus.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/oggopus)

Pure-Go (no cgo) Ogg/Opus encode and decode of mono PCM, with Telegram voice-note helpers (duration and waveform).

No cgo, no libopus and no ffmpeg: it builds with `CGO_ENABLED=0` on Linux and
macOS, amd64 and arm64. The Opus codec is
[gopus](https://github.com/thesyncim/gopus) (BSD-3-Clause), which decodes
SILK, CELT and hybrid audio like libopus does; oggopus adds the Ogg container,
the headers and the Telegram helpers.

## Install

```sh
go get github.com/aurimasniekis/go-x/oggopus@latest
```

## Usage

```go
// Send a voice note: any sample rate in, Ogg Opus + duration + waveform out.
vn, err := oggopus.EncodeVoiceNote(pcm)

// Receive one: 16 kHz mono PCM for speech recognition.
pcm, err := oggopus.Decode(oggBytes, oggopus.WithRate(16000))
```

`Encode` writes mono VoIP-mode Opus at about 32 kb/s in 20 ms packets, with
correct pre-skip and granule positions so the duration is exact. `Decode`
takes files from Telegram clients, opusenc and ffmpeg. `Probe` reads the
duration without decoding, and `Waveform` builds Telegram's 5-bit waveform.

## Guides

- [Telegram voice notes](docs/telegram-voice-notes.md): sending, receiving, the waveform format and how the output was checked.
- [Ogg Opus layout](docs/ogg-opus-format.md): what the encoder writes and the decoder accepts.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
