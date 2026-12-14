package elevenlabs_test

import (
	"os"
	"testing"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
)

// TestLive talks to the real ElevenLabs API. It is skipped unless
// ELEVENLABS_API_KEY is set; ELEVENLABS_VOICE_ID picks the voice (default:
// the first voice of the account). It spends a few characters of quota.
func TestLive(t *testing.T) {
	t.Parallel()
	key := os.Getenv("ELEVENLABS_API_KEY")
	if key == "" {
		t.Skip("ELEVENLABS_API_KEY is not set")
	}
	cl, err := elevenlabs.New(key)
	if err != nil {
		t.Fatal(err)
	}
	voice := os.Getenv("ELEVENLABS_VOICE_ID")
	if voice == "" {
		voices, err := cl.Voices(t.Context())
		if err != nil || len(voices) == 0 {
			t.Fatalf("Voices: %v (%d voices)", err, len(voices))
		}
		voice = voices[0].ID
	}
	cl, err = elevenlabs.New(key, elevenlabs.WithVoice(voice), elevenlabs.WithOutputRate(16000), elevenlabs.WithModel("eleven_flash_v2_5"))
	if err != nil {
		t.Fatal(err)
	}

	line, err := cl.Synthesize(t.Context(), "Hello there.")
	if err != nil || len(line.Audio.Samples) == 0 {
		t.Fatalf("Synthesize: %v", err)
	}
	// Speech goes round trip through batch recognition.
	tr, err := cl.Transcribe(t.Context(), line.Audio)
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	t.Logf("transcript: %q", tr.Text)

	s, err := cl.SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	take := speech.NewTake(16000)
	go func() {
		_ = s.Write(t.Context(), "Hello again, streaming this time.")
		_ = s.CloseSend(t.Context())
	}()
	if err := speech.Fill(t.Context(), take, s); err != nil {
		t.Fatalf("Fill: %v", err)
	}
	if take.Len() == 0 {
		t.Error("empty take")
	}

	rs, err := cl.Recognize(t.Context())
	if err != nil {
		t.Fatalf("Recognize: %v", err)
	}
	defer func() { _ = rs.Close() }()
	if err := rs.Write(t.Context(), audio.PCM{Rate: line.Audio.Rate, Samples: line.Audio.Samples}); err != nil {
		t.Fatal(err)
	}
	_ = rs.CloseSend(t.Context())
	for ev, err := range rs.Events(t.Context()) {
		if err != nil {
			t.Logf("recognition ended: %v", err)
			break
		}
		t.Logf("%s: %q", ev.Kind, ev.Text)
	}
}
