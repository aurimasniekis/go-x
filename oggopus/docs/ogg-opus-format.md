---
title: Ogg Opus layout
weight: 20
summary: "How oggopus writes and reads Ogg Opus files: header pages, pre-skip, granule positions, packet size limits and what the decoder tolerates."
---

oggopus implements the container itself (RFC 3533 and RFC 7845), about 300
lines, and uses [gopus](https://github.com/thesyncim/gopus) for the Opus
codec.

## What Encode writes

1. A first page (BOS) holding only `OpusHead`: version 1, one channel, the
   pre-skip, the sample rate of the input, output gain 0, mapping family 0.
2. A page holding only `OpusTags` with the vendor string `go-x oggopus` and
   no comments. Both header pages have granule 0.
3. Audio pages of up to 50 packets (one second), also split before 255
   segments. A page's granule position is the end of its last packet in 48 kHz
   samples, counting the pre-skip.
4. The last page has the EOS flag and the granule `pre-skip + input samples`
   (in 48 kHz units), which trims the padding of the last packet so that the
   played length equals the input length.

The pre-skip is the encoder lookahead: 312 samples at 48 kHz (6.5 ms). The
encoder gets whole 20 ms frames, padded with silence so its delay is flushed.
Stream serial is the CRC-32 of the samples unless `WithSerial` is given, so
output is deterministic.

## What Decode accepts

- Every page needs the `OggS` pattern, version 0 and a matching CRC, and must
  be complete. A cut-off file is `ErrInvalidOgg`.
- The first Opus stream (a BOS page starting `OpusHead`) is decoded. Other
  logical streams are skipped; pages after its EOS page (chained files) are
  ignored.
- Packets continued across pages are joined; a packet over 1 MiB is
  rejected.
- The decoder drops the pre-skip, trims to the last granule position, applies
  the output gain and averages two channels. More than two channels, or a
  mapping family other than 0, is `ErrUnsupported`.
- A file without granule positions decodes completely and `Probe` sums the
  packet durations from the headers.
