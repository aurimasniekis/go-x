package speech

import (
	"context"
	"fmt"
	"iter"
	"sync"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/audio/vad"
	"github.com/aurimasniekis/go-x/speech/internal/mailbox"
)

// segmentQueue is how many cut utterances wait for the transcriber before
// Write blocks.
const segmentQueue = 4

// Segmented turns a batch [Transcriber] into a streaming [Recognizer]: a
// voice activity detector configured by cfg cuts the audio into utterances,
// each utterance is transcribed on its own, and its text arrives as one
// [Final] event. A [SpeechStarted] event is emitted when the detector hears
// speech begin. It never emits partials, and it drops utterances whose text
// is [Blank].
//
// Audio of any sample rate is accepted and converted to cfg.Rate (default
// 16 kHz) before detection. Write blocks while four utterances are
// waiting for the transcriber. CloseSend flushes the utterance in progress.
// A transcription error ends the stream: Events yields it once, so wrap the
// result in [Resilient] to retry or fall back. Name is "segmented", or
// "segmented:" plus t's Name method when t has one.
//
// The returned Recognizer is safe for concurrent use; each stream follows
// the contract of [RecognitionStream].
func Segmented(t Transcriber, cfg vad.Config) Recognizer {
	name := "segmented"
	if n, ok := t.(interface{ Name() string }); ok {
		name += ":" + n.Name()
	}
	return &segmented{t: t, cfg: cfg, name: name}
}

type segmented struct {
	t    Transcriber
	cfg  vad.Config
	name string
}

// Name returns the recognizer's name.
func (r *segmented) Name() string { return r.name }

// Recognize returns a stream; it never fails.
func (r *segmented) Recognize(ctx context.Context) (RecognitionStream, error) {
	ctx, cancel := context.WithCancel(ctx)
	det := vad.New(r.cfg)
	s := &segmentedStream{
		det:    det,
		rate:   r.cfg.Rate,
		box:    mailbox.New[Event](DefaultEventBuffer),
		cancel: cancel,
		work:   make(chan audio.PCM, segmentQueue),
		done:   make(chan struct{}),
	}
	if s.rate <= 0 {
		s.rate = vad.DefaultRate
	}
	go s.transcribe(ctx, r.t)
	return s, nil
}

type segmentedStream struct {
	det    *vad.Detector
	rate   int
	box    *mailbox.Box[Event]
	cancel context.CancelFunc
	work   chan audio.PCM
	done   chan struct{}

	mu     sync.Mutex // guards det, closed and work's closing
	closed bool
	sent   bool
}

func (s *segmentedStream) transcribe(ctx context.Context, t Transcriber) {
	defer close(s.done)
	for {
		var p audio.PCM
		var ok bool
		select {
		case p, ok = <-s.work:
		case <-ctx.Done():
			s.box.Close(nil)
			return
		}
		if !ok {
			s.box.Close(nil)
			return
		}
		tr, err := t.Transcribe(ctx, p)
		if err != nil {
			if ctx.Err() != nil {
				s.box.Close(nil)
				return
			}
			s.box.Close(fmt.Errorf("segmented transcribe: %w", err))
			s.cancel()
			return
		}
		if Blank(tr.Text) {
			continue
		}
		s.box.Push(ctx, Event{Kind: Final, Text: tr.Text, Words: tr.Words, Language: tr.Language}, nil)
	}
}

// Write cuts p into utterances. It blocks while the transcriber is behind.
func (s *segmentedStream) Write(ctx context.Context, p audio.PCM) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.sent {
		return ErrClosed
	}
	if s.box.Closed() {
		return fmt.Errorf("%w: transcriber failed", ErrClosed)
	}
	samples := p.Resample(s.rate).Samples
	for _, ev := range s.det.Push(samples) {
		switch ev.Kind {
		case vad.Start:
			s.box.Push(ctx, Event{Kind: SpeechStarted}, mergeEvents)
		case vad.End:
			if err := s.enqueue(ctx, ev.Samples); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *segmentedStream) enqueue(ctx context.Context, samples []int16) error {
	select {
	case s.work <- audio.PCM{Rate: s.rate, Samples: samples}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("speech: %w", ctx.Err())
	case <-s.done:
		return ErrClosed
	}
}

// CloseSend flushes the utterance in progress and ends the audio.
func (s *segmentedStream) CloseSend(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.sent {
		return nil
	}
	s.sent = true
	if rest := s.det.Flush(); len(rest) > 0 {
		if err := s.enqueue(ctx, rest); err != nil {
			return err
		}
	}
	close(s.work)
	return nil
}

// Events yields finals as their utterances are transcribed.
func (s *segmentedStream) Events(ctx context.Context) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		for {
			ev, ok, err := s.box.Pop(ctx)
			if !ok {
				if err != nil {
					yield(Event{}, err)
				}
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
	}
}

// Close stops the transcriber goroutine and ends the stream.
func (s *segmentedStream) Close() error {
	s.cancel() // first, so a Write blocked on a full queue lets go of the lock
	<-s.done
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}
