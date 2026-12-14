package speech_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/audio/vad"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

type transcriberFunc func(context.Context, audio.PCM) (speech.Transcript, error)

func (f transcriberFunc) Transcribe(ctx context.Context, p audio.PCM) (speech.Transcript, error) {
	return f(ctx, p)
}

// burst returns d of loud 16 kHz audio, and quiet returns d of silence.
func burst(d time.Duration) audio.PCM {
	p := audio.PCM{Rate: 16000, Samples: make([]int16, int(d.Seconds()*16000))}
	for i := range p.Samples {
		p.Samples[i] = 8000
	}
	return p
}

func quiet(d time.Duration) audio.PCM {
	return audio.PCM{Rate: 16000, Samples: make([]int16, int(d.Seconds()*16000))}
}

func TestSegmentedTranscribesUtterances(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	tr := transcriberFunc(func(_ context.Context, p audio.PCM) (speech.Transcript, error) {
		if p.Rate != 16000 || len(p.Samples) == 0 {
			t.Errorf("utterance = rate %d, %d samples", p.Rate, len(p.Samples))
		}
		return speech.Transcript{Text: fmt.Sprintf("utterance %d", n.Add(1)), Language: "en"}, nil
	})
	rec := speech.Segmented(tr, vad.Config{})
	if rec.Name() != "segmented" {
		t.Errorf("Name = %q", rec.Name())
	}
	s, err := rec.Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	for _, p := range []audio.PCM{burst(400 * time.Millisecond), quiet(time.Second), burst(400 * time.Millisecond)} {
		if err := s.Write(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// The second utterance is still open: CloseSend flushes it.
	if err := s.CloseSend(ctx); err != nil {
		t.Fatal(err)
	}
	evs, err := collect(t, s)
	if err != nil {
		t.Fatal(err)
	}
	var finals []string
	starts := 0
	for _, ev := range evs {
		switch ev.Kind {
		case speech.SpeechStarted:
			starts++
		case speech.Final:
			finals = append(finals, ev.Text)
			if ev.Language != "en" {
				t.Errorf("language = %q", ev.Language)
			}
		case speech.Partial:
			t.Error("Segmented emitted a partial")
		}
	}
	if len(finals) != 2 || finals[0] != "utterance 1" || finals[1] != "utterance 2" || starts == 0 {
		t.Errorf("finals = %q, starts = %d", finals, starts)
	}
	if err := s.Write(ctx, quiet(time.Second)); !errors.Is(err, speech.ErrClosed) {
		t.Errorf("Write after CloseSend = %v", err)
	}
}

func TestSegmentedResamplesAndDropsBlank(t *testing.T) {
	t.Parallel()
	tr := transcriberFunc(func(context.Context, audio.PCM) (speech.Transcript, error) {
		return speech.Transcript{Text: "[music]"}, nil
	})
	s, err := speech.Segmented(tr, vad.Config{}).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Write(t.Context(), burst(500*time.Millisecond).Resample(48000)); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	evs, err := collect(t, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Kind == speech.Final {
			t.Errorf("blank transcript delivered: %+v", ev)
		}
	}
}

func TestSegmentedTranscriberFailureEndsStream(t *testing.T) {
	t.Parallel()
	tr := transcriberFunc(func(context.Context, audio.PCM) (speech.Transcript, error) {
		return speech.Transcript{}, speech.ErrUnavailable
	})
	s, err := speech.Segmented(tr, vad.Config{}).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Write(t.Context(), burst(400*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err = collect(t, s)
	if !errors.Is(err, speech.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}

type namedTranscriber struct{ transcriberFunc }

func (namedTranscriber) Name() string { return "whisper" }

func TestSegmentedName(t *testing.T) {
	t.Parallel()
	got := speech.Segmented(namedTranscriber{}, vad.Config{}).Name()
	if got != "segmented:whisper" {
		t.Errorf("Name = %q", got)
	}
}

func TestSegmentedConformance(t *testing.T) {
	t.Parallel()
	speechtest.Run(t, func(*testing.T) speech.Recognizer {
		return speech.Segmented(transcriberFunc(func(context.Context, audio.PCM) (speech.Transcript, error) {
			return speech.Transcript{}, nil
		}), vad.Config{})
	})
}
