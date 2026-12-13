package speechtest_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

func TestSynthesizeTone(t *testing.T) {
	t.Parallel()
	s := &speechtest.Synthesizer{Rate: 1000, PerChar: 10 * time.Millisecond}
	line, err := s.Synthesize(t.Context(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	if line.Audio.Rate != 1000 || len(line.Audio.Samples) != 30 || len(line.Align) != 3 ||
		line.Align[2].Start != 20*time.Millisecond || line.Align[2].End != 30*time.Millisecond {
		t.Errorf("line = %+v", line)
	}
	if got := s.Texts(); len(got) != 1 || got[0] != "abc" {
		t.Errorf("Texts = %v", got)
	}
	failing := &speechtest.Synthesizer{Err: speech.ErrQuotaExceeded}
	if _, err := failing.Synthesize(t.Context(), "x"); !errors.Is(err, speech.ErrQuotaExceeded) {
		t.Errorf("err = %v", err)
	}
}

func TestSynthesisStreamFailAfter(t *testing.T) {
	t.Parallel()
	s := &speechtest.Synthesizer{Err: speech.ErrUnavailable, FailAfter: 1}
	st, err := s.SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Write(t.Context(), "ok"); err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if err := st.Write(t.Context(), "boom"); !errors.Is(err, speech.ErrUnavailable) {
		t.Fatalf("second Write = %v", err)
	}
	n := 0
	var last error
	for _, err := range st.Chunks(t.Context()) {
		if err != nil {
			last = err
			break
		}
		n++
	}
	if n != 1 || !errors.Is(last, speech.ErrUnavailable) {
		t.Errorf("chunks = %d, err = %v", n, last)
	}
}

func TestRecognizerScript(t *testing.T) {
	t.Parallel()
	r := speechtest.NewRecognizer("fake",
		speechtest.Session{OpenErr: speech.ErrRateLimited},
		speechtest.Session{Steps: []speechtest.Step{
			{Event: speech.Event{Kind: speech.Final, Text: "a"}, AfterWrites: 1},
			{Err: speech.ErrSessionEnded, AfterWrites: 2},
		}},
	)
	if _, err := r.Recognize(t.Context()); !errors.Is(err, speech.ErrRateLimited) {
		t.Fatalf("first Recognize = %v", err)
	}
	s, err := r.Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := audio.PCM{Rate: 16000, Samples: []int16{1}}
	_ = s.Write(t.Context(), p)
	_ = s.Write(t.Context(), p)
	var got []string
	var last error
	for ev, err := range s.Events(t.Context()) {
		if err != nil {
			last = err
			break
		}
		got = append(got, ev.Text)
	}
	if len(got) != 1 || got[0] != "a" || !errors.Is(last, speech.ErrSessionEnded) {
		t.Errorf("events = %v, err = %v", got, last)
	}
	if err := s.Write(t.Context(), p); !errors.Is(err, speech.ErrSessionEnded) {
		t.Errorf("Write after failure = %v", err)
	}
	if _, err := r.Recognize(t.Context()); !errors.Is(err, speech.ErrUnavailable) {
		t.Errorf("Recognize without sessions = %v", err)
	}
	if r.Opened() != 3 || len(r.Audio()) != 2 || r.Name() != "fake" {
		t.Errorf("opened %d, audio %d", r.Opened(), len(r.Audio()))
	}
}

func TestSynthesizerConformance(t *testing.T) {
	t.Parallel()
	speechtest.RunSynthesizer(t, func(*testing.T) speech.StreamSynthesizer { return &speechtest.Synthesizer{} })
}

func TestTone(t *testing.T) {
	t.Parallel()
	if p := speechtest.Tone(5); p.Rate != speechtest.DefaultRate || len(p.Samples) != 5 || p.Samples[0] != speechtest.ToneLevel {
		t.Errorf("Tone = %+v", p)
	}
}
