package elevenlabs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
)

// collect reads every chunk of s.
func collect(t *testing.T, s speech.SynthesisStream) ([]speech.Chunk, error) {
	t.Helper()
	var out []speech.Chunk
	for c, err := range s.Chunks(t.Context()) {
		if err != nil {
			return out, err
		}
		out = append(out, c)
	}
	return out, nil
}

func TestDialogueStream(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, wsHandler(t, func(ctx context.Context, r *http.Request, c *websocket.Conn) {
		rec.request(r)
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			rec.add(m)
			if m["close_socket"] != nil {
				// Both messages are timed from their own start.
				sendMsg(ctx, c, map[string]any{"audio": pcmB64(2400), "alignment": map[string]any{
					"chars": []string{"H", "i"}, "charStartTimesMs": []float64{0, 50}, "charDurationsMs": []float64{50, 50},
				}})
				sendMsg(ctx, c, map[string]any{"audio": pcmB64(4800), "normalizedAlignment": map[string]any{
					"chars": []string{"y", "o"}, "charStartTimesMs": []float64{0, 100}, "charDurationsMs": []float64{100, 100},
				}})
				sendMsg(ctx, c, map[string]any{"isFinal": true})
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	var usage []speech.Usage
	cl := newClient(t, srv, elevenlabs.WithUsage(func(u speech.Usage) { usage = append(usage, u) }), elevenlabs.WithKeepAlive(0))
	s, err := cl.SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Write(t.Context(), "[laughs] Hi there"); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	chunks, err := collect(t, s)
	if err != nil {
		t.Fatal(err)
	}

	u, key := rec.requestURL()
	pu, _ := url.Parse(u)
	if pu.Path != "/v1/text-to-dialogue/stream-input" { //nolint:misspell // vendor endpoint name
		t.Errorf("path = %q", pu.Path)
	}
	for k, want := range map[string]string{"model_id": "eleven_v4_turbo", "output_format": "pcm_24000", "sync_alignment": "true"} {
		if got := pu.Query().Get(k); got != want {
			t.Errorf("query %s = %q, want %q", k, got, want)
		}
	}
	if key != testKey {
		t.Error("xi-api-key header missing")
	}
	wantMsgs := []map[string]any{
		{"voices": []any{"voice1"}},
		{"inputs": []any{map[string]any{"text": "[laughs] Hi there", "voice_id": "voice1"}}},
		{"close_socket": true},
	}
	if got := rec.all(); !reflect.DeepEqual(got, wantMsgs) {
		t.Errorf("messages = %v, want %v", got, wantMsgs)
	}
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d, want 2", len(chunks))
	}
	if chunks[0].Audio.Rate != 24000 || len(chunks[0].Audio.Samples) != 2400 {
		t.Errorf("chunk 0 audio = %d Hz, %d samples", chunks[0].Audio.Rate, len(chunks[0].Audio.Samples))
	}
	wantAlign := [][]speech.Char{
		{{R: 'H', Start: 0, End: 50 * time.Millisecond}, {R: 'i', Start: 50 * time.Millisecond, End: 100 * time.Millisecond}},
		// Second message starts after the 100 ms before it.
		{{R: 'y', Start: 100 * time.Millisecond, End: 200 * time.Millisecond}, {R: 'o', Start: 200 * time.Millisecond, End: 300 * time.Millisecond}},
	}
	for i, w := range wantAlign {
		if !reflect.DeepEqual(chunks[i].Align, w) {
			t.Errorf("chunk %d align = %v, want %v", i, chunks[i].Align, w)
		}
	}
	if len(usage) != 1 || usage[0].Service != speech.ServiceTTS || usage[0].Unit != "characters" || usage[0].Amount != 17 ||
		usage[0].Provider != "elevenlabs" || usage[0].Model != "eleven_v4_turbo" {
		t.Errorf("usage = %+v", usage)
	}
}

func TestSpeechStream(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, wsHandler(t, func(ctx context.Context, r *http.Request, c *websocket.Conn) {
		rec.request(r)
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			rec.add(m)
			if txt, ok := m["text"].(string); ok && txt == "" {
				// Timed from the start of the take: used as is.
				sendMsg(ctx, c, map[string]any{"audio": pcmB64(2400), "alignment": map[string]any{
					"chars": []string{"H"}, "charStartTimesMs": []float64{0}, "charDurationsMs": []float64{100},
				}})
				sendMsg(ctx, c, map[string]any{"audio": pcmB64(2400), "alignment": map[string]any{
					"chars": []string{"i"}, "charStartTimesMs": []float64{100}, "charDurationsMs": []float64{100},
				}})
				sendMsg(ctx, c, map[string]any{"isFinal": true})
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	cl := newClient(t, srv, elevenlabs.WithModel("eleven_flash_v2_5"), elevenlabs.WithKeepAlive(0),
		elevenlabs.WithLanguage("en"),
		elevenlabs.WithVoiceSettings(elevenlabs.VoiceSettings{Stability: new(0.5), Speed: new(1.1)}))
	s, err := cl.SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	// A tag split over two writes, a tag-only write and a trailing tag.
	for _, text := range []string{"Hello [lau", "ghs] world", "[whispers]", " bye. [sighs]"} {
		if err := s.Write(t.Context(), text); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	chunks, err := collect(t, s)
	if err != nil {
		t.Fatal(err)
	}

	u, _ := rec.requestURL()
	pu, _ := url.Parse(u)
	if want := "/v1/text-to-speech/voice1/stream-input"; pu.Path != want {
		t.Errorf("path = %q, want %q", pu.Path, want)
	}
	for k, want := range map[string]string{
		"model_id": "eleven_flash_v2_5", "output_format": "pcm_24000", "sync_alignment": "true",
		"auto_mode": "true", "inactivity_timeout": "60", "language_code": "en",
	} {
		if got := pu.Query().Get(k); got != want {
			t.Errorf("query %s = %q, want %q", k, got, want)
		}
	}
	wantMsgs := []map[string]any{
		{"text": " ", "voice_settings": map[string]any{"stability": 0.5, "speed": 1.1}},
		{"text": "Hello "},
		{"text": "world "},
		{"text": " bye. "},
		{"text": ""},
	}
	if got := rec.all(); !reflect.DeepEqual(got, wantMsgs) {
		gj, _ := json.Marshal(got)
		t.Errorf("messages = %s", gj)
	}
	if len(chunks) != 2 || chunks[1].Align[0].Start != 100*time.Millisecond || chunks[0].Align[0].R != 'H' {
		t.Errorf("chunks = %+v", chunks)
	}
}

func TestStreamKeepAlive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		model string
		want  map[string]any
	}{
		{"dialog", "eleven_v3", map[string]any{"keep_alive": true}},
		{"speech", "eleven_multilingual_v2", map[string]any{"text": " "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := make(chan map[string]any, 8)
			srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
				for {
					m, err := readMsg(ctx, c)
					if err != nil {
						return
					}
					got <- m
				}
			}))
			clk := clock.NewFake(time.Unix(0, 0))
			cl := newClient(t, srv, elevenlabs.WithModel(tc.model), elevenlabs.WithClock(clk), elevenlabs.WithKeepAlive(5*time.Second))
			s, err := cl.SynthesizeStream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			<-got // the first message
			if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
				t.Fatal(err)
			}
			clk.Advance(5 * time.Second)
			select {
			case m := <-got:
				if !reflect.DeepEqual(m, tc.want) {
					t.Errorf("keep-alive = %v, want %v", m, tc.want)
				}
			case <-t.Context().Done():
				t.Fatal("no keep-alive")
			}
		})
	}
}

func TestStreamNeedsVoice(t *testing.T) {
	t.Parallel()
	cl, err := elevenlabs.New(testKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.SynthesizeStream(t.Context()); err == nil {
		t.Error("SynthesizeStream without a voice succeeded")
	}
	if _, err := cl.Synthesize(t.Context(), "hi"); err == nil {
		t.Error("Synthesize without a voice succeeded")
	}
}

func TestStreamWriteAfterCloseSend(t *testing.T) {
	t.Parallel()
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			if _, err := readMsg(ctx, c); err != nil {
				return
			}
		}
	}))
	s, err := newClient(t, srv).SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Errorf("second CloseSend = %v", err)
	}
	if err := s.Write(t.Context(), "late"); err == nil {
		t.Error("Write after CloseSend succeeded")
	}
}
