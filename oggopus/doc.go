// Package oggopus encodes and decodes Ogg Opus audio in pure Go, with no cgo
// and no libopus or ffmpeg on the machine. It is built for Telegram voice
// notes, which are mono Ogg Opus files sent with a duration and a waveform.
//
// # Decoding
//
// [Decode] reads a whole Ogg Opus file, as recorded by Telegram clients,
// opusenc or ffmpeg, and returns mono [audio.PCM]: 48 kHz by default, or 8,
// 12, 16 or 24 kHz with [WithRate]. SILK, CELT and hybrid packets of every
// frame size are supported. [Probe] reads the duration and headers without
// decoding.
//
// # Encoding
//
// [Encode] writes mono PCM as Ogg Opus: VoIP mode, 20 ms packets, variable
// bitrate around 32 kb/s, with correct OpusHead and OpusTags pages, pre-skip
// and granule positions so players report the exact duration.
// [EncodeVoiceNote] adds the whole-second duration and the waveform that
// Telegram's sendVoice wants, and [Waveform] builds that waveform alone.
//
// # Safety and concurrency
//
// All functions are pure and safe for concurrent use; there is no I/O, so
// there is no context. Input is untrusted: pages are checksummed, packet and
// audio sizes are bounded ([WithMaxDuration]) and a panic inside the codec is
// recovered and returned as [ErrInvalidOgg]. The codec is the pure-Go
// github.com/thesyncim/gopus, which matches libopus sample for sample on
// SILK and hybrid audio.
package oggopus
