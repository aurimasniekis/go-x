package elevenlabs_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
)

func TestSynthesizeSpeechAPI(t *testing.T) {
	t.Parallel()
	var path, query, key string
	var body map[string]any
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query, key = r.URL.Path, r.URL.RawQuery, r.Header.Get("xi-api-key")
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"audio_base64":"` + pcmB64(2400) + `","alignment":{"characters":["x"],"chars":["H","i"],
			"character_start_times_seconds":[0],"char_start_times_ms":[0,60],"char_durations_ms":[60,40]}}`))
	}))
	var usage []speech.Usage
	cl := newClient(t, srv, elevenlabs.WithModel("eleven_multilingual_v2"), elevenlabs.WithOutputRate(24000), elevenlabs.WithLanguage("en"),
		elevenlabs.WithVoiceSettings(elevenlabs.VoiceSettings{Stability: new(0.3), UseSpeakerBoost: new(true)}),
		elevenlabs.WithUsage(func(u speech.Usage) { usage = append(usage, u) }))
	line, err := cl.Synthesize(t.Context(), "[laughs] Hi")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/text-to-speech/voice1/with-timestamps" || query != "output_format=pcm_24000" || key != testKey {
		t.Errorf("request = %s?%s key ok=%v", path, query, key == testKey)
	}
	want := map[string]any{
		"text": "Hi", "model_id": "eleven_multilingual_v2", "language_code": "en",
		"voice_settings": map[string]any{"stability": 0.3, "use_speaker_boost": true},
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %v, want %v", body, want)
	}
	if line.Text != "Hi" || line.Audio.Rate != 24000 || len(line.Audio.Samples) != 2400 {
		t.Errorf("line = %q, %d Hz, %d samples", line.Text, line.Audio.Rate, len(line.Audio.Samples))
	}
	wantAlign := []speech.Char{{R: 'H', Start: 0, End: 60 * time.Millisecond}, {R: 'i', Start: 60 * time.Millisecond, End: 100 * time.Millisecond}}
	if !reflect.DeepEqual(line.Align, wantAlign) {
		t.Errorf("align = %v", line.Align)
	}
	if len(usage) != 1 || usage[0].Amount != 2 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestSynthesizeDialogueAPI(t *testing.T) {
	t.Parallel()
	var path, query string
	var body map[string]any
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.RawQuery
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"audio_base64":"` + pcmB64(480) + `","normalized_alignment":{"characters":["a"],
			"characters_start_times_seconds":[0],"characters_end_times_seconds":[0.02],"chars":["a"],"charStartTimesMs":[0],"charDurationsMs":[20]}}`))
	}))
	cl := newClient(t, srv, elevenlabs.WithModel("eleven_v3"), elevenlabs.WithOutputRate(48000))
	line, err := cl.Synthesize(t.Context(), "[whispers] a")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/text-to-dialogue/with-timestamps" || query != "output_format=pcm_48000" { //nolint:misspell // vendor endpoint name
		t.Errorf("request = %s?%s", path, query)
	}
	want := map[string]any{"model_id": "eleven_v3", "inputs": []any{map[string]any{"text": "[whispers] a", "voice_id": "voice1"}}}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %v, want %v", body, want)
	}
	if line.Text != "[whispers] a" || line.Audio.Rate != 48000 || len(line.Align) != 1 {
		t.Errorf("line = %+v", line)
	}
}

func TestSynthesizeBlank(t *testing.T) {
	t.Parallel()
	srv := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request for blank text") }))
	line, err := newClient(t, srv, elevenlabs.WithModel("eleven_flash_v2_5")).Synthesize(t.Context(), " [laughs] ")
	if err != nil || len(line.Audio.Samples) != 0 || line.Audio.Rate != 24000 {
		t.Errorf("Synthesize = %+v, %v", line, err)
	}
}

func TestSynthesizeBadResponse(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"not json": "<html>", "bad audio": `{"audio_base64":"!!!"}`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := serve(t, status(200, body))
			if _, err := newClient(t, srv).Synthesize(t.Context(), "hi"); err == nil {
				t.Error("no error")
			}
		})
	}
}

func TestTranscribe(t *testing.T) {
	t.Parallel()
	fields := map[string]string{}
	var wav []byte
	var key string
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key = r.Header.Get("xi-api-key")
		if r.URL.Path != "/v1/speech-to-text" {
			t.Errorf("path = %q", r.URL.Path)
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(part)
			if part.FormName() == "file" {
				wav = b
			} else {
				fields[part.FormName()] = string(b)
			}
		}
		_, _ = w.Write([]byte(`{"language_code":"en","language_probability":0.99,"text":"turn the lights on","words":[
			{"text":"turn","start":0.1,"end":0.3,"type":"word","speaker_id":"speaker_0"},
			{"text":" ","start":0.3,"end":0.4,"type":"spacing"},
			{"text":"(laughs)","start":0.4,"end":0.5,"type":"audio_event"},
			{"text":"lights","start":0.5,"end":0.9,"type":"word"}]}`))
	}))
	var usage []speech.Usage
	cl := newClient(t, srv, elevenlabs.WithLanguage("en"), elevenlabs.WithUsage(func(u speech.Usage) { usage = append(usage, u) }))
	// One second at 48 kHz: uploaded as 16 kHz.
	got, err := cl.Transcribe(t.Context(), silence(48000, 48000))
	if err != nil {
		t.Fatal(err)
	}
	if key != testKey {
		t.Error("missing key")
	}
	wantFields := map[string]string{"model_id": "scribe_v2", "timestamps_granularity": "word", "tag_audio_events": "false", "language_code": "en"}
	if !reflect.DeepEqual(fields, wantFields) {
		t.Errorf("fields = %v", fields)
	}
	pcm, err := audio.DecodeWAV(wav)
	if err != nil || pcm.Rate != 16000 || len(pcm.Samples) < 15990 || len(pcm.Samples) > 16010 {
		t.Errorf("uploaded WAV: %d Hz, %d samples, %v", pcm.Rate, len(pcm.Samples), err)
	}
	want := speech.Transcript{Text: "turn the lights on", Language: "en", Words: []speech.Word{
		{Text: "turn", Start: 100 * time.Millisecond, End: 300 * time.Millisecond, Speaker: "speaker_0"},
		{Text: "lights", Start: 500 * time.Millisecond, End: 900 * time.Millisecond},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("transcript = %+v", got)
	}
	if len(usage) != 1 || usage[0].Service != speech.ServiceSTT || usage[0].Model != "scribe_v2" || usage[0].Amount < 0.99 || usage[0].Amount > 1.01 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestTranscribeEmpty(t *testing.T) {
	t.Parallel()
	srv := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request for empty audio") }))
	got, err := newClient(t, srv).Transcribe(t.Context(), audio.PCM{Rate: 16000})
	if err != nil || got.Text != "" {
		t.Errorf("Transcribe = %+v, %v", got, err)
	}
}

func TestVoices(t *testing.T) {
	t.Parallel()
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/voices" || r.Header.Get("xi-api-key") != testKey {
			t.Errorf("request = %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte(`{"voices":[{"voice_id":"v1","name":"Rachel","category":"premade","description":"calm","preview_url":"https://example.com/p.mp3","labels":{"accent":"american"}},{"voice_id":"v2","name":"Bob"}]}`))
	}))
	got, err := newClient(t, srv).Voices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []elevenlabs.Voice{
		{ID: "v1", Name: "Rachel", Category: "premade", Description: "calm", PreviewURL: "https://example.com/p.mp3", Labels: map[string]string{"accent": "american"}},
		{ID: "v2", Name: "Bob"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("voices = %+v", got)
	}
}

func TestBaseURLSchemes(t *testing.T) {
	t.Parallel()
	srv := serve(t, status(200, `{"voices":[]}`))
	u, _ := url.Parse(srv.URL)
	u.Scheme = "ws" // a ws(s) base is accepted for HTTP calls too
	if _, err := newClient(t, srv, elevenlabs.WithBaseURL(u.String()+"/")).Voices(t.Context()); err != nil {
		t.Errorf("Voices over ws base URL: %v", err)
	}
}
