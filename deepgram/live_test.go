package deepgram_test

import (
	"os"
	"testing"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/deepgram"
)

// TestLive talks to the real Deepgram API. It is skipped unless
// DEEPGRAM_API_KEY is set. It sends a second of silence, so it spends a
// second of audio and checks only that both endpoints answer and the live
// stream ends cleanly after CloseSend.
func TestLive(t *testing.T) {
	t.Parallel()
	key := os.Getenv("DEEPGRAM_API_KEY")
	if key == "" {
		t.Skip("DEEPGRAM_API_KEY is not set")
	}
	cl, err := deepgram.New(key)
	if err != nil {
		t.Fatal(err)
	}
	silence := audio.PCM{Rate: 16000, Samples: make([]int16, 16000)}

	tr, err := cl.Transcribe(t.Context(), silence)
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	t.Logf("transcript: %q", tr.Text)

	rs, err := cl.Recognize(t.Context())
	if err != nil {
		t.Fatalf("Recognize: %v", err)
	}
	defer func() { _ = rs.Close() }()
	if err := rs.Write(t.Context(), silence); err != nil {
		t.Fatal(err)
	}
	if err := rs.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	for ev, err := range rs.Events(t.Context()) {
		if err != nil {
			t.Fatalf("recognition ended with %v", err)
		}
		t.Logf("%s: %q", ev.Kind, ev.Text)
	}
}
