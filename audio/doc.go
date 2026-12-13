// Package audio provides plain types and functions for mono 16-bit PCM
// speech audio, the common currency of speech providers.
//
// The central type is [PCM]: a sample rate plus signed 16-bit samples. It
// converts to and from little-endian bytes ([FromBytes], [PCM.Bytes]),
// reports its [PCM.Duration] and RMS [PCM.Level], and resamples with linear
// interpolation ([PCM.Resample]), which is the right trade-off for speech.
//
// WAV files are read with [DecodeWAV] (any channel count, downmixed to
// mono) and written with [PCM.WAV] or, for audio that is still arriving,
// with a [WAVWriter] that patches its header as it goes.
//
// A [Chunker] turns arbitrary pushes of audio into fixed-duration frames at
// a target rate, which is the shape streaming speech APIs want, and a
// [Meter] counts the seconds of audio sent, which is what streaming
// recognition is billed by. The subpackage audio/vad provides an
// energy-based voice activity detector that cuts a continuous stream into
// utterances.
//
// The zero [PCM] is valid empty audio. [PCM] values are plain data: share
// them freely as long as nobody modifies Samples concurrently. [Chunker] and
// [WAVWriter] are not safe for concurrent use; [Meter] is. The package does
// no audio capture or playback and no codec beyond WAV.
package audio
