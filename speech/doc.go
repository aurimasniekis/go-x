// Package speech defines the vendor-neutral layer an application programs
// against for streaming speech recognition (speech to text) and synthesis
// (text to speech), and the building blocks around it. Providers implement
// the interfaces in their own modules; this package adds what every
// application needs on top.
//
// # Recognition
//
// A [Recognizer] opens a [RecognitionStream]: audio goes in with Write (any
// sample rate, see package audio), [Event]s come out of Events as an
// [iter.Seq2]. Write blocks until the provider has accepted the audio, which
// is the backpressure; Events coalesces partials when the consumer is slow
// and never drops finals. A [Transcriber] converts a whole recording, and
// [Segmented] turns one into a streaming Recognizer with voice activity
// detection. [NewResilient] wraps a Recognizer with retries (backoff on an
// injectable clock), a fallback provider, optional replay of buffered audio,
// health reports and usage metering.
//
// # Synthesis
//
// A [Synthesizer] speaks a whole text into a [Line]; a [StreamSynthesizer]
// opens a [SynthesisStream] that takes text piece by piece and yields audio
// [Chunk]s with character alignment on a single clock. [Splitter] cuts a
// language model's streamed output into sentences, [Speakable] and
// [StripTags] clean text for speaking, a [Take] collects a line whose audio
// is still arriving so several readers can follow it ([Fill] feeds it), and
// a [Pacer] plays queued takes through a sink that wants fixed frames at
// fixed times, with silence in between, gap counting and barge-in.
//
// # Errors
//
// Providers report failures as [*ProviderError] wrapping one of the
// sentinels ([ErrUnauthorized], [ErrQuotaExceeded], [ErrInvalidRequest],
// [ErrRateLimited], [ErrUnavailable], [ErrSessionEnded]); [IsFatal] and
// [IsTemporary] classify any error. Turn-taking policy (barge-in decisions,
// hesitation) is left to applications.
//
// # Zero values and concurrency
//
// Interfaces state their own rules: a Recognizer or synthesizer is safe for
// concurrent use, a stream is driven by one writer and one consumer. [Take],
// [Pacer] and [Resilient] are safe for concurrent use; [Splitter] is not.
// Nothing in the package touches the network, logs without a [WithLogger],
// or reads the wall clock except through [WithClock]. Package speechtest
// provides scripted fakes and conformance suites.
package speech
