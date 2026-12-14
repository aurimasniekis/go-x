package elevenlabs_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

// ttsServer answers a synthesis session: it echoes a little audio and ends
// when the client finishes the text.
func ttsServer(t *testing.T) http.Handler {
	t.Helper()
	return wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			if txt, ok := m["text"].(string); ok && txt == "" || m["close_socket"] != nil {
				sendMsg(ctx, c, map[string]any{"audio": pcmB64(240), "isFinal": true})
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	})
}

func TestStreamSynthesizerConformance(t *testing.T) {
	t.Parallel()
	for name, model := range map[string]string{"dialog": "eleven_v4_turbo", "speech": "eleven_flash_v2_5"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			speechtest.RunSynthesizer(t, func(t *testing.T) speech.StreamSynthesizer {
				t.Helper()
				return newClient(t, serve(t, ttsServer(t)), elevenlabs.WithModel(model))
			})
		})
	}
}

func TestRecognizerConformance(t *testing.T) {
	t.Parallel()
	speechtest.Run(t, func(t *testing.T) speech.Recognizer {
		t.Helper()
		return newClient(t, serve(t, scribe(t, &recorder{}, nil)))
	})
}
