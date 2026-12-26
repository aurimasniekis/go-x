package anthropic_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
)

var update = flag.Bool("update", false, "rewrite golden files")

// recorder is a fake Messages API server that replays a scripted reply and
// remembers what it received.
type recorder struct {
	mu      sync.Mutex
	bodies  [][]byte
	headers []http.Header
	paths   []string
}

func (r *recorder) record(req *http.Request) []byte {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies = append(r.bodies, body)
	r.headers = append(r.headers, req.Header.Clone())
	r.paths = append(r.paths, req.URL.RequestURI())
	return body
}

func (r *recorder) last(t *testing.T) ([]byte, http.Header) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.bodies) == 0 {
		t.Fatal("the server received no request")
	}
	return r.bodies[len(r.bodies)-1], r.headers[len(r.headers)-1]
}

// serve starts a server answering every request with h and returns the
// client options pointing at it: base URL, HTTP client and API key, in
// that order. The client is the server's own, with a transport of its own:
// closing any test server closes the idle connections of
// [http.DefaultTransport], which can break a request of a parallel test.
func serve(t *testing.T, h http.HandlerFunc) (*recorder, []anthropic.Option) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return rec, []anthropic.Option{
		anthropic.WithBaseURL(srv.URL),
		anthropic.WithHTTPClient(srv.Client()),
		anthropic.WithAPIKey("sk-test-key"),
	}
}

// jsonReply answers with a JSON body and records the request.
func jsonReply(rec *recorder, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

// sseReply answers with the given SSE text and records the request.
func sseReply(rec *recorder, sse string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	}
}

// sseEvents renders (event name, JSON data) pairs as an SSE document.
func sseEvents(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", pairs[i], pairs[i+1])
	}
	return b.String()
}

func userReq(text string) *core.Request {
	return &core.Request{Model: "claude-test", Messages: []core.Message{core.User(text)}}
}

func collect(t *testing.T, p core.Provider, req *core.Request) (*core.Response, []core.Event, error) {
	t.Helper()
	var events []core.Event
	var err error
	for ev, e := range p.Stream(t.Context(), req) {
		if e != nil {
			err = e
			break
		}
		events = append(events, ev)
	}
	resp, cerr := core.Collect(func(yield func(core.Event, error) bool) {
		for i := range events {
			if !yield(events[i], nil) {
				return
			}
		}
		if err != nil {
			yield(core.Event{}, err)
		}
	})
	if err == nil {
		err = cerr
	}
	return resp, events, err
}

// golden compares got (JSON) with testdata/golden/<name>.json.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Indent(&buf, got, "", "  "); err != nil {
		t.Fatalf("body is not JSON: %v\n%s", err, got)
	}
	buf.WriteByte('\n')
	path := filepath.Join("testdata", "golden", name+".json")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden file (run go test -update): %v", err)
	}
	if !bytes.Equal(want, buf.Bytes()) {
		t.Errorf("request body differs from %s (run go test -update to accept):\n--- got ---\n%s--- want ---\n%s", path, buf.Bytes(), want)
	}
}

const okMessage = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`

// flush sends buffered response bytes to the client.
func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
