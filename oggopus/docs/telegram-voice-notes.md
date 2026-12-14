---
title: Telegram voice notes
weight: 10
summary: "Sending and receiving Telegram voice notes with oggopus: what Telegram expects, EncodeVoiceNote, the waveform format, decoding incoming notes and how the output was checked."
---

Telegram voice notes are mono Ogg Opus files. Clients record 48 kHz audio with
libopus in VoIP mode (mostly hybrid or SILK, 20 ms packets, about 32 kb/s)
and send, next to the file, a duration in seconds and a waveform.

## Sending

```go
vn, err := oggopus.EncodeVoiceNote(pcm) // any sample rate
// Telegram Bot API sendVoice: upload vn.OGG as "voice", duration=vn.Duration.
// MTProto DocumentAttributeAudio{Voice: true, Duration: vn.Duration, Waveform: vn.Waveform}.
```

- `Duration` is the length in whole seconds, rounded up, never below 1.
- `OGG` has the correct OpusHead, OpusTags, pre-skip and granule positions,
  so the played duration equals the input duration.
- `Waveform` is the 100-bar waveform the Telegram apps draw.

Use [`oggopus.Waveform`](https://pkg.go.dev/github.com/aurimasniekis/go-x/oggopus#Waveform)
with another bar count if your API wants one.

### Waveform format

Each bar is the peak sample magnitude of an equal slice of the audio, scaled
to 0..31 against the loudest bar (so a quiet note still fills the height) and
stored in 5 bits. Bits are packed least significant first, so value `i`
starts at bit `5*i` of the byte stream. 100 bars take 63 bytes: 62 bytes and
a last byte with four used bits. `UnpackWaveform` reads it the way Telegram
does, `len(b)*8/5` values.

## Receiving

```go
pcm, err := oggopus.Decode(ogg, oggopus.WithRate(16000)) // for speech recognition
```

`Decode` handles every Opus mode and frame size, so notes from any client
decode, not only SILK ones. Telegram's downloaded files can be stereo in rare
cases; they are averaged to mono. Limit untrusted input with
`WithMaxDuration` (default ten minutes, checked before any audio is allocated) and a size limit on the download.

## Speed

The benchmarks `BenchmarkEncode60s` and `BenchmarkDecode60s` (`go test -bench .`)
time a 60 s note. Decoding takes well under a second and encoding under a
second even on a busy shared machine; the codec costs about 1.2 times libopus in CPU. Lower `WithComplexity` to trade
quality for speed if you encode long notes on slow machines.

## How the output was checked

Round trips are tested in Go: duration within a packet, waveform correlation
at least 0.85 and RMS envelope correlation at least 0.95. Waveform SNR is not
used, because perceptual coding at 32 kb/s keeps only about 8 dB of it even
in libopus.

Encoded files were also checked with ffmpeg 8.1 and libopus:

```sh
ffprobe -v error -show_entries stream=codec_name,sample_rate,channels -of default=nw=1 note.opus
ffmpeg -v error -c:a libopus -i note.opus -f s16le -ar 48000 -ac 1 - | wc -c   # 2 bytes per sample
```

A 3.01 s input played back as 288 960 bytes, exactly 144 480 samples, and a
2.5 s input at 16 kHz as exactly 120 000 samples at 48 kHz. Both opened in
ffmpeg's own Opus decoder without warnings. Before the first release a note
should also be sent through a real Telegram chat to confirm playback,
duration and waveform.
