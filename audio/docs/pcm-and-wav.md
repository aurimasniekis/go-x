---
title: PCM, WAV and resampling
weight: 10
summary: "How PCM represents audio, converting to and from bytes and WAV files, which WAV files decode, and what linear resampling does and does not do."
---

`audio.PCM` is a sample rate and mono signed 16-bit samples. Everything
else in the module takes or returns one, so convert at the edges.

## Bytes

Speech APIs usually exchange raw little-endian s16 ("pcm_s16le"):

```go
pcm := audio.FromBytes(24000, payload) // an odd trailing byte is ignored
out := pcm.Bytes()
```

`Duration()` is derived from the rate (zero when the rate is not
positive) and `Level()` is the RMS amplitude from 0 to 1.

## Resampling

`pcm.Resample(16000)` uses linear interpolation. That is cheap enough for
real time and fine for speech, but it does not low-pass filter: it is not
suitable for music or for large downsampling ratios of wideband audio.

- Same rate: the receiver is returned and shares its `Samples`.
- A non-positive rate (either side) gives the empty `PCM`.
- Resampling does not modify its input.

## WAV

`pcm.WAV()` returns a complete mono 16-bit file. `audio.DecodeWAV` reads
one back:

| Input | Result |
| ----- | ------ |
| 16-bit PCM, any channel count | decoded; channels are averaged to mono |
| `WAVE_FORMAT_EXTENSIBLE` with PCM subformat | decoded |
| declared size larger than the data present | read to the end of the input |
| float, 8-bit, 24-bit, compressed | `ErrUnsupportedFormat` |
| not RIFF/WAVE, truncated, no fmt or data chunk | `ErrNotWAV` |

```go
pcm, err := audio.DecodeWAV(b)
switch {
case errors.Is(err, audio.ErrNotWAV):
    // not a WAV at all
case errors.Is(err, audio.ErrUnsupportedFormat):
    // convert to 16-bit PCM first
}
```

`DecodeWAV` never panics, so it is safe for untrusted uploads; limit the
input size yourself.

## Recording while audio arrives

A `WAVWriter` writes to any `io.WriteSeeker` (a file, typically). The
header is written with unknown sizes first, so a crash leaves a file that
`DecodeWAV` and most players still read. `Flush` patches the sizes and
keeps writing; `Close` patches them for good and does not close the
destination.

```go
w := audio.NewWAVWriter(f, 16000)
defer w.Close()
for samples := range incoming {
    if err := w.Write(samples); err != nil {
        return err
    }
}
```
