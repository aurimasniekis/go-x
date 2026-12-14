package speechtest

import (
	"context"
	"fmt"
	"iter"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/internal/mailbox"
)

// Defaults of a zero [Synthesizer].
const (
	// DefaultRate is the sample rate of fake speech: 24 kHz.
	DefaultRate = 24000
	// DefaultPerChar is the duration of speech per character: 20 ms.
	DefaultPerChar = 20 * time.Millisecond
	// ToneLevel is the sample value of fake speech.
	ToneLevel = 1000
)

// Synthesizer is a fake [speech.Synthesizer] and [speech.StreamSynthesizer].
// Its speech is a constant tone, PerChar long per character, with one aligned
// [speech.Char] per character, so tests can predict lengths and timing
// exactly. The zero value works with the defaults. Safe for concurrent use.
type Synthesizer struct {
	// Rate is the sample rate of the audio; default [DefaultRate].
	Rate int
	// PerChar is the speech duration per character; default
	// [DefaultPerChar].
	PerChar time.Duration
	// Err, when set, makes Synthesize fail with it, and makes a stream fail
	// on its FailAfter-th Write.
	Err error
	// FailAfter is the number of Write calls a stream accepts before it
	// fails with Err; with Err set and FailAfter 0 the stream fails on the
	// first Write.
	FailAfter int

	mu    sync.Mutex
	texts []string
}

// Texts returns every text passed to Synthesize or written to a stream.
func (s *Synthesizer) Texts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.texts...)
}

func (s *Synthesizer) rate() int {
	if s.Rate > 0 {
		return s.Rate
	}
	return DefaultRate
}

func (s *Synthesizer) perChar() time.Duration {
	if s.PerChar > 0 {
		return s.PerChar
	}
	return DefaultPerChar
}

// speak returns the chunk for text that starts offset into the stream.
func (s *Synthesizer) speak(text string, offset time.Duration) speech.Chunk {
	per := s.perChar()
	perSamples := int(int64(per) * int64(s.rate()) / int64(time.Second))
	var c speech.Chunk
	c.Audio.Rate = s.rate()
	at := offset
	for _, r := range text {
		c.Align = append(c.Align, speech.Char{R: r, Start: at, End: at + per})
		at += per
		for range perSamples {
			c.Audio.Samples = append(c.Audio.Samples, ToneLevel)
		}
	}
	return c
}

// Synthesize returns the tone for text.
func (s *Synthesizer) Synthesize(_ context.Context, text string) (*speech.Line, error) {
	s.mu.Lock()
	s.texts = append(s.texts, text)
	s.mu.Unlock()
	if s.Err != nil {
		return nil, s.Err
	}
	c := s.speak(text, 0)
	return &speech.Line{Text: text, Audio: c.Audio, Align: c.Align}, nil
}

// SynthesizeStream opens a stream that answers every Write with the tone for
// that text, in one chunk, with alignment on a single clock.
func (s *Synthesizer) SynthesizeStream(context.Context) (speech.SynthesisStream, error) {
	return &synthStream{s: s, box: mailbox.New[speech.Chunk](1024)}, nil
}

type synthStream struct {
	s   *Synthesizer
	box *mailbox.Box[speech.Chunk]

	mu     sync.Mutex
	writes int
	offset time.Duration
	closed bool
	sent   bool
	failed error
}

// Write answers text with its tone, in one chunk.
func (st *synthStream) Write(ctx context.Context, text string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	switch {
	case st.closed || st.sent:
		return speech.ErrClosed
	case st.failed != nil:
		return st.failed
	}
	if st.s.Err != nil && st.writes >= st.s.FailAfter {
		st.failed = st.s.Err
		st.box.Close(st.s.Err)
		return st.failed
	}
	st.writes++
	st.s.mu.Lock()
	st.s.texts = append(st.s.texts, text)
	st.s.mu.Unlock()
	c := st.s.speak(text, st.offset)
	st.offset += time.Duration(len(c.Align)) * st.s.perChar()
	if !st.box.Push(ctx, c, nil) {
		return fmt.Errorf("speechtest: push chunk: %w", speech.ErrClosed)
	}
	return nil
}

// CloseSend ends the text; Chunks ends after the audio already produced.
func (st *synthStream) CloseSend(context.Context) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return speech.ErrClosed
	}
	if !st.sent {
		st.sent = true
		if st.failed == nil {
			st.box.Close(nil)
		}
	}
	return nil
}

// Chunks yields the audio chunks.
func (st *synthStream) Chunks(ctx context.Context) iter.Seq2[speech.Chunk, error] {
	return func(yield func(speech.Chunk, error) bool) {
		for {
			c, ok, err := st.box.Pop(ctx)
			if !ok {
				if err != nil {
					yield(speech.Chunk{}, err)
				}
				return
			}
			if !yield(c, nil) {
				return
			}
		}
	}
}

// Close ends the stream.
func (st *synthStream) Close() error {
	st.mu.Lock()
	st.closed = true
	st.mu.Unlock()
	st.box.Close(nil)
	return nil
}

// Tone returns n samples of the fake tone at the default rate.
func Tone(n int) audio.PCM {
	p := audio.PCM{Rate: DefaultRate, Samples: make([]int16, n)}
	for i := range p.Samples {
		p.Samples[i] = ToneLevel
	}
	return p
}
