package mcpserver_test

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

const token = "Bearer test-token"

// note is one note of the fake API.
type note struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Text  string   `json:"text,omitempty"`
	Tags  []string `json:"tags,omitempty"`
	Rev   int      `json:"rev"`
}

// notesAPI is a fake application API under /api, matching
// testdata/notes.json. It requires the bearer token and answers errors in
// the {"error":{...}} shape, except a missing note, which is problem+json.
type notesAPI struct {
	mu    sync.Mutex
	notes map[string]*note
	next  int
	// last is the last request the API saw, for mapping assertions.
	last *http.Request
}

func newNotesAPI() *notesAPI {
	return &notesAPI{notes: map[string]*note{"n1": {ID: "n1", Title: "first", Tags: []string{"a"}, Rev: 1}}, next: 2}
}

func (a *notesAPI) lastRequest() *http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func apiErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": msg}})
}

func (a *notesAPI) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/notes", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"count": len(a.notes), "tags": r.URL.Query()["tag"], "limit": r.URL.Query().Get("limit")})
	})
	mux.HandleFunc("POST /api/notes", func(w http.ResponseWriter, r *http.Request) {
		var in note
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Title == "" {
			apiErr(w, http.StatusUnprocessableEntity, "invalid_note", "a note needs a title")
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		in.ID, in.Rev = "n"+strconv.Itoa(a.next), 1
		a.next++
		a.notes[in.ID] = &in
		w.Header().Set("Location", "/api/notes/"+in.ID)
		writeJSON(w, http.StatusCreated, in)
	})
	mux.HandleFunc("GET /api/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		n, ok := a.notes[r.PathValue("id")]
		if !ok {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "about:blank", "title": "Not Found", "status": 404, "detail": "no note " + r.PathValue("id"),
			})
			return
		}
		w.Header().Set("ETag", strconv.Quote(strconv.Itoa(n.Rev)))
		writeJSON(w, http.StatusOK, n)
	})
	mux.HandleFunc("PUT /api/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		n, ok := a.notes[r.PathValue("id")]
		if !ok {
			apiErr(w, http.StatusNotFound, "not_found", "no such note")
			return
		}
		if r.Header.Get("If-Match") != strconv.Quote(strconv.Itoa(n.Rev)) {
			w.Header().Set("Retry-After", "0")
			apiErr(w, http.StatusPreconditionFailed, "stale", "the note changed since you read it")
			return
		}
		var in note
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apiErr(w, http.StatusBadRequest, "bad_json", err.Error())
			return
		}
		in.ID, in.Rev = n.ID, n.Rev+1
		a.notes[n.ID] = &in
		writeJSON(w, http.StatusOK, in)
	})
	mux.HandleFunc("DELETE /api/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.notes, r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"user": "alice"})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.last = r
		a.mu.Unlock()
		if r.Header.Get("Authorization") != token {
			apiErr(w, http.StatusUnauthorized, "unauthenticated", "a valid token is required")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// notesTools returns the tools of testdata/notes.json.
func notesTools(t *testing.T, opts ...mcpserver.OpenAPIOption) []mcpserver.Tool {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("testdata", "notes.json"))
	if err != nil {
		t.Fatal(err)
	}
	tools, err := mcpserver.FromOpenAPI(doc, opts...)
	if err != nil {
		t.Fatalf("FromOpenAPI: %v", err)
	}
	return tools
}

// fixedToken sends the test token on every call, as a stdio server would.
func fixedToken(context.Context, *mcp.CallToolRequest) http.Header {
	return http.Header{"Authorization": {token}}
}

// connect serves s over in-memory transports and returns a client session.
func connect(t *testing.T, s *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v1"}, nil)
	cs, err := client.Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// golden compares got with testdata/name, or rewrites it with -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if diff := cmp.Diff(string(want), string(got)); diff != "" {
		t.Errorf("%s differs (-want +got):\n%s", name, diff)
	}
}

// structured decodes a result's structured content.
func structured(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("structured content %s: %v", b, err)
	}
	return m
}

// fakeClock is a manual clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// windowLimiter allows n calls per key per window of its clock, like a
// fixed-window rate limiter.
type windowLimiter struct {
	mu     sync.Mutex
	clock  *fakeClock
	n      int
	window time.Duration
	start  map[string]time.Time
	count  map[string]int
}

func newWindowLimiter(c *fakeClock, n int, window time.Duration) *windowLimiter {
	return &windowLimiter{clock: c, n: n, window: window, start: map[string]time.Time{}, count: map[string]int{}}
}

func (l *windowLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock.Now()
	if s, ok := l.start[key]; !ok || now.Sub(s) >= l.window {
		l.start[key], l.count[key] = now, 0
	}
	if l.count[key] >= l.n {
		return false, l.window - now.Sub(l.start[key])
	}
	l.count[key]++
	return true, 0
}
