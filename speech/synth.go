package speech

import (
	"context"
	"iter"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

// Char is one character of synthesized text with the time it is spoken.
// Applications use it for subtitles and lip sync.
type Char struct {
	// R is the character.
	R rune
	// Start and End are offsets from the start of the line or take, never
	// from the start of one chunk or message.
	Start, End time.Duration
}

// Line is a finished piece of synthesized speech.
type Line struct {
	// Text is the text that was spoken.
	Text string
	// Audio is the speech.
	Audio audio.PCM
	// Align holds per-character timing when the provider reports it; nil
	// otherwise. Times are offsets from the start of Audio.
	Align []Char
}

// Synthesizer turns a whole text into a [Line]. Providers implement it in
// their own modules. Implementations are safe for concurrent use.
type Synthesizer interface {
	// Synthesize speaks text and returns the finished audio. Errors are
	// classified with [IsTemporary].
	Synthesize(ctx context.Context, text string) (*Line, error)
}

// StreamSynthesizer opens streaming synthesis sessions, where text arrives
// piece by piece (for example from a language model) and audio starts before
// the text is complete. Implementations are safe for concurrent use.
type StreamSynthesizer interface {
	// SynthesizeStream opens a session. ctx covers the connection attempt
	// and the lifetime of the stream's background work.
	SynthesizeStream(ctx context.Context) (SynthesisStream, error)
}

// Chunk is a piece of audio produced by a [SynthesisStream].
type Chunk struct {
	// Audio is the speech of this chunk; every chunk of a stream has the
	// same sample rate.
	Audio audio.PCM
	// Align holds timing of the characters spoken in this chunk, with times
	// measured from the start of the stream's audio (providers whose wire
	// format times each message from its own start must offset them). Nil
	// when the provider reports no alignment.
	Align []Char
}

// SynthesisStream is one live synthesis session: text goes in with Write,
// audio comes out of Chunks.
//
// Write and CloseSend are called from one goroutine at a time; Chunks is
// read by one consumer concurrently with them; Close may be called from any
// goroutine and is idempotent. After Close, Write and CloseSend return an
// error wrapping [ErrClosed].
type SynthesisStream interface {
	// Write sends the next piece of text. It blocks until the provider has
	// accepted it, which is the backpressure.
	Write(ctx context.Context, text string) error
	// CloseSend marks the end of the text; the remaining audio still
	// arrives and Chunks then ends.
	CloseSend(ctx context.Context) error
	// Chunks returns the audio in order. It ends after the provider has
	// finished (following CloseSend or Close) or yields one error and ends.
	// Call it once per stream; ctx stops the iteration, not the stream.
	Chunks(ctx context.Context) iter.Seq2[Chunk, error]
	// Close ends the session and releases its resources.
	Close() error
}
