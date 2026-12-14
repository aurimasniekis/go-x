package deepgram_test

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/deepgram"
	"github.com/aurimasniekis/go-x/speech"
)

const testKey = "dg-secret-key-0123456789"

// frame is 100 ms of silence at 16 kHz: exactly one binary message.
func frame() audio.PCM { return audio.PCM{Rate: 16000, Samples: make([]int16, 1600)} }

// incoming is one message the fake server received.
type incoming struct {
	binary bool
	bytes  int
	typ    string // the "type" of a control message
}

// recorder collects what a fake server saw, for assertions after the stream
// has ended.
type recorder struct {
	mu   sync.Mutex
	msgs []incoming
	url  string
	auth string
}

func (r *recorder) add(m incoming) {
	r.mu.Lock()
	r.msgs = append(r.msgs, m)
	r.mu.Unlock()
}

func (r *recorder) all() []incoming {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]incoming(nil), r.msgs...)
}

// controls returns the types of the control messages, in order.
func (r *recorder) controls() []string {
	var out []string
	for _, m := range r.all() {
		if !m.binary {
			out = append(out, m.typ)
		}
	}
	return out
}

// audioBytes returns the number of audio bytes received.
func (r *recorder) audioBytes() int {
	n := 0
	for _, m := range r.all() {
		if m.binary {
			n += m.bytes
		}
	}
	return n
}

func (r *recorder) request(req *http.Request) {
	r.mu.Lock()
	r.url = req.URL.String()
	r.auth = req.Header.Get("Authorization")
	r.mu.Unlock()
}

func (r *recorder) requestInfo() (rawURL, auth string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.url, r.auth
}

// socket is what a fake server's hook can do.
type socket struct{ c *websocket.Conn }

func (s socket) send(v any) {
	b, _ := json.Marshal(v)
	_ = s.c.Write(context.Background(), websocket.MessageText, b)
}

func (s socket) closeNormally() { _ = s.c.Close(websocket.StatusNormalClosure, "") }

// listen is a fake Deepgram live socket. It records every message, calls
// on (when set) with the message and, for audio, its 1-based number, and
// answers CloseStream the way Deepgram does: a Metadata message and a normal
// close. on returns true to skip that default.
func listen(t *testing.T, rec *recorder, on func(s socket, m incoming, nth int) bool) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.request(r)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(1 << 24)
		s := socket{c: c}
		nth := 0
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			m := incoming{binary: typ == websocket.MessageBinary, bytes: len(b)}
			if !m.binary {
				var v struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(b, &v)
				m.typ = v.Type
			} else {
				nth++
			}
			rec.add(m)
			if on != nil && on(s, m, nth) {
				continue
			}
			if m.typ == "CloseStream" {
				b, _ := json.Marshal(map[string]any{"type": "Metadata", "request_id": "r1", "channels": 1})
				_ = c.Write(r.Context(), websocket.MessageText, b)
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	})
}

// scripted answers the nth audio frame with msgs[n-1] (one message each, so
// that a consumer reading one event per frame sees no coalescing) and lets
// extra handle the rest.
func scripted(msgs []any, extra func(s socket, m incoming) bool) func(socket, incoming, int) bool {
	return func(s socket, m incoming, nth int) bool {
		if m.binary && nth >= 1 && nth <= len(msgs) {
			s.send(msgs[nth-1])
			return true
		}
		return extra != nil && extra(s, m)
	}
}

// wordsOf makes wire words for text: a quarter second each.
func wordsOf(text string, speaker *int) []any {
	var out []any
	for i, w := range strings.Fields(text) {
		m := map[string]any{"word": strings.ToLower(w), "start": float64(i) * 0.25, "end": float64(i)*0.25 + 0.2, "confidence": 0.99}
		if speaker != nil {
			m["speaker"] = *speaker
		}
		out = append(out, m)
	}
	return out
}

// result builds a Results message.
func result(text string, final, speechFinal bool) map[string]any {
	return resultWith(final, speechFinal, map[string]any{"transcript": text, "confidence": 0.9, "words": wordsOf(text, nil)})
}

// resultWith builds a Results message around an alternative.
func resultWith(final, speechFinal bool, alt map[string]any) map[string]any {
	return map[string]any{
		"type": "Results", "channel_index": []int{0, 1}, "duration": 1.0, "start": 0.0,
		"is_final": final, "speech_final": speechFinal,
		"channel": map[string]any{"alternatives": []any{alt}},
	}
}

func typed(t string) map[string]any { return map[string]any{"type": t} }

// newClient returns a client for srv with test defaults plus opts.
func newClient(t *testing.T, srv *httptest.Server, opts ...deepgram.Option) deepgram.Client {
	t.Helper()
	base := []deepgram.Option{deepgram.WithBaseURL(srv.URL)}
	c, err := deepgram.New(testKey, append(base, opts...)...)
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

// status returns a handler that answers every request with a Deepgram style
// error body.
func status(code int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})
}

// events reads every event of s until it ends.
func events(t *testing.T, s speech.RecognitionStream) ([]speech.Event, error) {
	t.Helper()
	var out []speech.Event
	for ev, err := range s.Events(t.Context()) {
		if err != nil {
			return out, err
		}
		out = append(out, ev)
	}
	return out, nil
}

// puller reads a stream's events one at a time.
type puller struct {
	next func() (speech.Event, error, bool)
	stop func()
}

func pull(t *testing.T, s speech.RecognitionStream) *puller {
	t.Helper()
	next, stop := iter.Pull2(s.Events(t.Context()))
	t.Cleanup(stop)
	return &puller{next: next, stop: stop}
}

// one returns the next event, failing the test if the stream ended or failed.
func (p *puller) one(t *testing.T) speech.Event {
	t.Helper()
	ev, err, ok := p.next()
	if !ok || err != nil {
		t.Fatalf("no event (ok=%v, err=%v)", ok, err)
	}
	return ev
}

// rest returns the events until the end and the error that ended them.
func (p *puller) rest() ([]speech.Event, error) {
	var out []speech.Event
	for {
		ev, err, ok := p.next()
		if !ok {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, ev)
	}
}
