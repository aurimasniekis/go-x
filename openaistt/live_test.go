package openaistt_test

import (
	"os"
	"testing"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/openaistt"
)

// TestLive talks to a real service. It is skipped unless OPENAISTT_API_KEY is
// set; OPENAISTT_BASE_URL and OPENAISTT_MODEL select another provider. It
// uploads one second of silence, which costs next to nothing.
func TestLive(t *testing.T) {
	t.Parallel()
	key := os.Getenv("OPENAISTT_API_KEY")
	if key == "" {
		t.Skip("OPENAISTT_API_KEY is not set")
	}
	opts := []openaistt.Option{}
	if u := os.Getenv("OPENAISTT_BASE_URL"); u != "" {
		opts = append(opts, openaistt.WithBaseURL(u))
	}
	if m := os.Getenv("OPENAISTT_MODEL"); m != "" {
		opts = append(opts, openaistt.WithModel(m))
	}
	c, err := openaistt.New(key, opts...)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := c.Transcribe(t.Context(), audio.PCM{Rate: 16000, Samples: make([]int16, 16000)})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	t.Logf("transcript: %q", tr.Text)
}
