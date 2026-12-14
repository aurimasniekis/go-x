package elevenlabs_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/elevenlabs"
)

const testKey = "xi-secret-key-0123456789"

// pcmB64 returns n samples of a constant tone as base64 little-endian PCM.
func pcmB64(n int) string {
	p := audio.PCM{Rate: 24000, Samples: make([]int16, n)}
	for i := range p.Samples {
		p.Samples[i] = 1000
	}
	return base64.StdEncoding.EncodeToString(p.Bytes())
}

// wsHandler upgrades the request and hands the socket to fn, then closes it.
func wsHandler(t *testing.T, fn func(ctx context.Context, r *http.Request, c *websocket.Conn)) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(1 << 24)
		fn(r.Context(), r, c)
	})
}

// readMsg reads one JSON message from the socket.
func readMsg(ctx context.Context, c *websocket.Conn) (map[string]any, error) {
	_, b, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	err = json.Unmarshal(b, &m)
	return m, err
}

func sendMsg(ctx context.Context, c *websocket.Conn, v any) {
	b, _ := json.Marshal(v)
	_ = c.Write(ctx, websocket.MessageText, b)
}

// recorder collects what a fake server saw, for assertions after the stream
// has ended.
type recorder struct {
	mu   sync.Mutex
	msgs []map[string]any
	url  string
	key  string
}

func (r *recorder) add(m map[string]any) {
	r.mu.Lock()
	r.msgs = append(r.msgs, m)
	r.mu.Unlock()
}

func (r *recorder) all() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.msgs...)
}

func (r *recorder) request(req *http.Request) {
	r.mu.Lock()
	r.url = req.URL.String()
	r.key = req.Header.Get("xi-api-key")
	r.mu.Unlock()
}

func (r *recorder) requestURL() (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.url, r.key
}

// newClient returns a client for srv with test defaults plus opts.
func newClient(t *testing.T, srv *httptest.Server, opts ...elevenlabs.Option) elevenlabs.Client {
	t.Helper()
	base := []elevenlabs.Option{elevenlabs.WithBaseURL(srv.URL), elevenlabs.WithVoice("voice1"), elevenlabs.WithFlushQuiet(40 * time.Millisecond)}
	c, err := elevenlabs.New(testKey, append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func serve(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// status returns a handler that answers every request with an ElevenLabs
// style error body.
func status(code int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})
}

// audioOf decodes the audio_base_64 field of a Scribe input message.
func audioOf(m map[string]any) []byte {
	s, _ := m["audio_base_64"].(string)
	b, _ := base64.StdEncoding.DecodeString(s)
	return b
}
