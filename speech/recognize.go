package speech

import (
	"context"
	"iter"

	"github.com/aurimasniekis/go-x/audio"
)

// Recognizer opens streaming speech recognition sessions. Providers
// implement it in their own modules; [Resilient] and [Segmented] build one
// from others. Implementations are safe for concurrent use: every call to
// Recognize returns an independent stream.
type Recognizer interface {
	// Name identifies the provider in logs, health reports and usage. It
	// never contains credentials or URLs with credentials.
	Name() string
	// Recognize opens a stream. ctx covers the connection attempt and the
	// lifetime of the stream's background work: canceling it ends the
	// stream like Close. Errors are classified with [IsTemporary].
	Recognize(ctx context.Context) (RecognitionStream, error)
}

// RecognitionStream is one live recognition session: audio goes in with
// Write, transcripts come out of Events.
//
// Write and CloseSend are called from one goroutine at a time (typically
// the audio producer); Events is read by one consumer, concurrently with
// them; Close may be called from any goroutine at any time and is
// idempotent. After Close or a terminal error, Write and CloseSend return an
// error wrapping [ErrClosed] (or the terminal error).
type RecognitionStream interface {
	// Write sends audio at any sample rate; the provider converts it. It
	// blocks until the provider has accepted the audio (a socket write or a
	// bounded queue), which is the stream's backpressure: a slow network
	// slows the producer instead of growing memory.
	Write(ctx context.Context, p audio.PCM) error
	// CloseSend marks the end of the audio: the provider flushes or commits
	// what it holds, and Events delivers the remaining finals and then ends.
	CloseSend(ctx context.Context) error
	// Events returns the stream's events in order. The sequence ends after
	// the provider has finished (following CloseSend or Close) or yields one
	// error and ends. Partials may be coalesced when the consumer is slower
	// than the provider (only the newest is kept); finals are never dropped.
	// Call it once per stream; ctx stops the iteration, not the stream.
	Events(ctx context.Context) iter.Seq2[Event, error]
	// Close ends the stream and releases its resources.
	Close() error
}

// Transcriber converts a whole recording to text (batch recognition).
// [Segmented] turns one into a streaming [Recognizer].
type Transcriber interface {
	// Transcribe returns the transcript of p, which may have any sample
	// rate. A recording without speech yields an empty Transcript, not an
	// error.
	Transcribe(ctx context.Context, p audio.PCM) (Transcript, error)
}
