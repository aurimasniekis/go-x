package openaistt_test

import (
	"context"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/audio/vad"
	"github.com/aurimasniekis/go-x/openaistt"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

// TestRecognizerConformance runs the speechtest suite against the client
// behind speech.Segmented, which is how it streams.
func TestRecognizerConformance(t *testing.T) {
	t.Parallel()
	speechtest.Run(t, func(t *testing.T) speech.Recognizer {
		t.Helper()
		srv := serve(t, transcriptions(t, &recorder{}, `{"text":"hello"}`))
		return speech.Segmented(newClient(t, srv), vad.Config{})
	})
}

// TestSegmented checks that utterances cut by the detector are uploaded one
// by one and come back as finals.
func TestSegmented(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, transcriptions(t, rec, `{"text":"hello there"}`))
	r := speech.Segmented(newClient(t, srv, openaistt.WithLanguage("en")), vad.Config{})
	if r.Name() != "segmented:openaistt" {
		t.Errorf("Name = %q", r.Name())
	}
	s, err := r.Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	for range 2 {
		for _, n := range []int{6400, 16000} { // 400 ms of speech, 1 s of silence
			p := quiet(n)
			if n == 6400 {
				p = loud(n)
			}
			if err := s.Write(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.CloseSend(ctx); err != nil {
		t.Fatal(err)
	}
	var finals []string
	var started int
	for ev, err := range s.Events(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		switch ev.Kind {
		case speech.SpeechStarted:
			started++
		case speech.Final:
			finals = append(finals, ev.Text)
		case speech.Partial:
			t.Errorf("unexpected partial %q", ev.Text)
		}
	}
	if got := strings.Join(finals, "|"); got != "hello there|hello there" || started == 0 {
		t.Errorf("finals = %q, started = %d", got, started)
	}
	if n := len(rec.all()); n != 2 {
		t.Errorf("%d uploads, want 2", n)
	}
}
