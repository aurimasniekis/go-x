package elevenlabs_test

import (
	"os"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/elevenlabs"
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

	// Alignment of both wire APIs must run forward on the take's clock.
	for _, model := range []string{"eleven_flash_v2_5", "eleven_v4_turbo"} {
		mc, err := elevenlabs.New(key, elevenlabs.WithVoice(voice), elevenlabs.WithOutputRate(16000), elevenlabs.WithModel(model))
		if err != nil {
			t.Fatal(err)
		}
		checkLiveStream(t, mc, model)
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

// checkLiveStream synthesizes a few sentences and checks the chunks: audio
// arrives, alignment starts never decrease and the last character ends no
// later than the audio does.
func checkLiveStream(t *testing.T, cl elevenlabs.Client, model string) {
	t.Helper()
	s, err := cl.SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	go func() {
		_ = s.Write(t.Context(), "Hello again, streaming this time. ")
		_ = s.Write(t.Context(), "Here is a second sentence, so there are several chunks.")
		_ = s.CloseSend(t.Context())
	}()
	var samples, rate int
	var prev, end time.Duration
	for c, err := range s.Chunks(t.Context()) {
		if err != nil {
			t.Fatalf("%s: Chunks: %v", model, err)
		}
		samples += len(c.Audio.Samples)
		rate = c.Audio.Rate
		for _, ch := range c.Align {
			if ch.Start < prev {
				t.Errorf("%s: alignment goes back: %q starts at %v after %v", model, ch.R, ch.Start, prev)
			}
			prev = ch.Start
			end = max(end, ch.End)
		}
	}
	if samples == 0 {
		t.Fatalf("%s: no audio", model)
	}
	if total := time.Duration(samples) * time.Second / time.Duration(rate); end > total+50*time.Millisecond {
		t.Errorf("%s: alignment ends at %v, audio is %v long", model, end, total)
	}
}
