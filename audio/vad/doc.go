// Package vad cuts a continuous stream of mono 16-bit speech audio into
// utterances with a small energy-based voice activity detector.
//
// A [Detector] looks at 20 ms frames. A frame is voiced when its RMS level
// exceeds the larger of a fixed [Config.Level] and three times a tracked
// noise floor, so noise that rises gradually from below Level raises the bar instead of
// triggering speech. Steady noise that is already above the bar when the
// stream starts (or after a long silence) counts as speech and is only cut
// at [Config.Max]. Speech starts after [Config.MinSpeech] of voiced
// audio (shorter bursts such as clicks are ignored) and ends after
// [Config.Silence] without voiced frames or when the utterance reaches
// [Config.Max]. The utterance returned includes [Config.Preroll] of audio
// from before the start and [Config.Trail] of silence after the end.
//
// This is a cheap detector for cutting audio for batch transcription and for
// barge-in hints, not a replacement for a model-based one. A Detector is not
// safe for concurrent use; the zero value is not usable, create one with
// [New].
package vad
