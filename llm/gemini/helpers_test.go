package gemini_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/gemini"
)

// recorded is a request the fake API received.
type recorded struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

// api is a fake Gemini API for one test.
type api struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []recorded
}

// newAPI starts a server that records every request and then calls h.
func newAPI(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) *api {
	t.Helper()
	a := &api{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		a.reqs = append(a.reqs, recorded{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), body})
		a.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *api) last(t *testing.T) recorded {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.reqs) == 0 {
		t.Fatal("the fake API received no request")
	}
	return a.reqs[len(a.reqs)-1]
}

func (a *api) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.reqs)
}

// client returns a client for the fake API with the test API key.
func (a *api) client(t *testing.T, opts ...gemini.Option) *gemini.Client {
	t.Helper()
	opts = append([]gemini.Option{gemini.WithBaseURL(a.srv.URL), gemini.WithAPIKey("test-key")}, opts...)
	c, err := gemini.New(opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func writeSSE(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// reply serves a fixed body for both generateContent and
// streamGenerateContent: JSON for the first, SSE for the second.
func reply(jsonBody, sseBody string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			writeSSE(w, sseBody)
			return
		}
		writeJSON(w, http.StatusOK, jsonBody)
	}
}

const okJSON = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`

func simpleRequest() *core.Request {
	return &core.Request{Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Hi")}}
}

// describe renders events compactly for comparison.
func describe(events []core.Event) []string {
	var out []string
	for i := range events {
		ev := &events[i]
		switch ev.Kind {
		case core.EventStart:
			out = append(out, "start "+ev.Model)
		case core.EventPartStart:
			s := fmt.Sprintf("part_start %d %s", ev.Index, ev.Part.Kind)
			switch {
			case ev.Part.ToolCall != nil:
				s += " " + ev.Part.ToolCall.Name + " " + ev.Part.ToolCall.ID
			case ev.Part.Sealed != nil:
				s += " " + ev.Part.Sealed.Type + "=" + ev.Part.Sealed.Data
			}
			out = append(out, s)
		case core.EventDelta:
			out = append(out, fmt.Sprintf("delta %d %q", ev.Index, ev.Delta))
		case core.EventPartStop:
			out = append(out, fmt.Sprintf("part_stop %d", ev.Index))
		case core.EventUsage:
			out = append(out, "usage")
		case core.EventStop:
			out = append(out, "stop "+string(ev.Stop))
		case core.EventUnknown:
			out = append(out, "unknown")
		}
	}
	return out
}

// streamAll drains a stream, returning the events and the error that ended it.
func streamAll(t *testing.T, p core.Provider, req *core.Request) ([]core.Event, error) {
	t.Helper()
	var events []core.Event
	for ev, err := range p.Stream(t.Context(), req) {
		if err != nil {
			return events, err
		}
		events = append(events, ev)
	}
	return events, nil
}
