package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

const callBody = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_note","arguments":{"id":"n1"}}}`

// post sends one MCP message to h and returns the recorded answer.
func post(h http.Handler, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "https://notes.example.com/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Authorization", token)
	r.RemoteAddr = "192.0.2.7:4321"
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHandlerCall(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	s, err := mcpserver.New(nil, notesTools(t), mcpserver.InProcess(api.Handler(), mcpserver.WithPathPrefix("/api")))
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(mcpserver.HandlerOptions{Authenticate: func(r *http.Request) bool { return r.Header.Get("Authorization") == token }})
	w := post(h, callBody, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var resp struct {
		Result mcp.CallToolResult `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if resp.Result.IsError {
		t.Fatalf("tool error: %s", w.Body)
	}
	// The MCP request's token and client address reached the API.
	last := api.lastRequest()
	if last.Header.Get("Authorization") != token || last.RemoteAddr != "192.0.2.7:4321" {
		t.Errorf("API saw Authorization %q from %q", last.Header.Get("Authorization"), last.RemoteAddr)
	}
}

func TestHandlerRefusals(t *testing.T) {
	t.Parallel()
	srv := mcp.NewServer(&mcp.Implementation{Name: "x"}, nil)
	opts := mcpserver.HandlerOptions{
		Authenticate:     func(r *http.Request) bool { return r.Header.Get("Authorization") == token },
		ResourceMetadata: "https://notes.example.com/.well-known/oauth-protected-resource",
		Scopes:           []string{"notes:read", "notes:write"},
		Realm:            "notes",
		MaxRequestBytes:  256,
		TrustedOrigins:   []string{"https://console.example.com", "not an origin"},
	}
	h := mcpserver.NewHandler(srv, opts)
	tests := []struct {
		name      string
		body      string
		edit      func(*http.Request)
		status    int
		challenge string
		detail    string
	}{
		{
			name: "no token", body: callBody, edit: func(r *http.Request) { r.Header.Del("Authorization") }, status: http.StatusUnauthorized,
			challenge: `Bearer realm="notes", resource_metadata="https://notes.example.com/.well-known/oauth-protected-resource", scope="notes:read notes:write"`,
			detail:    "authentication required",
		},
		{name: "batch", body: " \n\t[" + callBody + "]", status: http.StatusBadRequest, detail: "JSON-RPC batches are not supported"},
		{
			name: "cross-site browser", body: callBody, edit: func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			status: http.StatusForbidden, detail: "cross-origin",
		},
		{
			name: "cross-origin without fetch metadata", body: callBody, edit: func(r *http.Request) { r.Header.Set("Origin", "https://evil.example.net") },
			status: http.StatusForbidden, detail: "cross-origin",
		},
		{name: "trusted origin", body: callBody, edit: func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			r.Header.Set("Origin", "https://console.example.com")
		}, status: http.StatusOK},
		{name: "too large", body: `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("x", 300) + `"}}`, status: http.StatusRequestEntityTooLarge},
		{name: "loopback with another host", body: callBody, edit: func(r *http.Request) { r.RemoteAddr = "127.0.0.1:5555" }, status: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := post(h, tt.body, tt.edit)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tt.status, w.Body)
			}
			if got := w.Header().Get("WWW-Authenticate"); got != tt.challenge {
				t.Errorf("challenge = %q, want %q", got, tt.challenge)
			}
			if tt.detail == "" {
				return
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
				t.Errorf("Content-Type = %q", ct)
			}
			var p map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
				t.Fatal(err)
			}
			if p["status"] != float64(tt.status) || !strings.Contains(fmt.Sprint(p["detail"]), tt.detail) {
				t.Errorf("problem = %v", p)
			}
		})
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://notes.example.com/mcp", nil)
	r.Header.Set("Authorization", token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405 (stateless)", w.Code)
	}
}

func TestHandlerCrossOriginProtection(t *testing.T) {
	t.Parallel()
	srv := mcp.NewServer(&mcp.Implementation{Name: "x"}, nil)
	authenticate := func(r *http.Request) bool { return r.Header.Get("Authorization") == token }
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	tests := []struct {
		name     string
		disabled bool
		header   map[string]string
		status   int
	}{
		{name: "default cross-site", header: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://assistant.example.net"}, status: http.StatusForbidden},
		{name: "default foreign origin", header: map[string]string{"Origin": "https://assistant.example.net"}, status: http.StatusForbidden},
		{name: "disabled cross-site", disabled: true, header: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://assistant.example.net"}, status: http.StatusOK},
		{name: "disabled foreign origin", disabled: true, header: map[string]string{"Origin": "https://assistant.example.net"}, status: http.StatusOK},
		{name: "disabled still authenticates", disabled: true, header: map[string]string{"Sec-Fetch-Site": "cross-site", "Authorization": "Bearer wrong"}, status: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := mcpserver.NewHandler(srv, mcpserver.HandlerOptions{
				Authenticate:                 authenticate,
				DisableCrossOriginProtection: tt.disabled,
			})
			w := post(h, ping, func(r *http.Request) {
				for k, v := range tt.header {
					r.Header.Set(k, v)
				}
			})
			if w.Code != tt.status {
				t.Errorf("status = %d, want %d: %s", w.Code, tt.status, w.Body)
			}
		})
	}
}

func TestHandlerChallengeQuoting(t *testing.T) {
	t.Parallel()
	h := mcpserver.NewHandler(mcp.NewServer(&mcp.Implementation{Name: "x"}, nil), mcpserver.HandlerOptions{
		Authenticate: func(*http.Request) bool { return false },
		Realm:        "café \"x\" \\ y\r\nX-Evil: 1",
	})
	want := `Bearer realm="café \"x\" \\ yX-Evil: 1"`
	if got := post(h, callBody, nil).Header().Get("WWW-Authenticate"); got != want {
		t.Errorf("challenge = %q, want %q", got, want)
	}
}

func TestHandlerLeadingWhitespaceBounded(t *testing.T) {
	t.Parallel()
	h := mcpserver.NewHandler(mcp.NewServer(&mcp.Implementation{Name: "x"}, nil), mcpserver.HandlerOptions{
		AllowUnauthenticated: true,
	})
	w := post(h, strings.Repeat(" ", 1<<20)+"["+callBody+"]", nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "too much whitespace") {
		t.Errorf("status = %d, body %q; want 400 about whitespace", w.Code, w.Body.String())
	}
}

func TestHandlerDefaultChallenge(t *testing.T) {
	t.Parallel()
	h := mcpserver.NewHandler(mcp.NewServer(&mcp.Implementation{Name: "x"}, nil), mcpserver.HandlerOptions{
		Authenticate: func(*http.Request) bool { return false },
	})
	if got := post(h, callBody, nil).Header().Get("WWW-Authenticate"); got != `Bearer realm="mcp"` {
		t.Errorf("challenge = %q", got)
	}
}

type echoIn struct {
	Text string `json:"text"`
}

func TestObserveCalls(t *testing.T) {
	t.Parallel()
	srv := mcp.NewServer(&mcp.Implementation{Name: "typed"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, map[string]string, error) {
		if in.Text == "" {
			return nil, nil, errFake
		}
		return nil, map[string]string{"text": in.Text}, nil
	})
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	var mu sync.Mutex
	var got []mcpserver.CallInfo
	srv.AddReceivingMiddleware(mcpserver.ObserveCalls(func(_ context.Context, c mcpserver.CallInfo) {
		mu.Lock()
		defer mu.Unlock()
		c.Err = nil
		got = append(got, c)
	}, clock.Now))
	h := mcpserver.NewHandler(srv, mcpserver.HandlerOptions{AllowUnauthenticated: true})
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/list"}`,
	} {
		if w := post(h, body, nil); w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
	}
	want := []mcpserver.CallInfo{
		{Tool: "echo", Outcome: mcpserver.OutcomeOK},
		{Tool: "echo", Outcome: mcpserver.OutcomeError},
		{Tool: "nope", Outcome: mcpserver.OutcomeError},
	}
	mu.Lock()
	defer mu.Unlock()
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("observed (-want +got):\n%s", diff)
	}
}

type fakeError struct{}

func (fakeError) Error() string { return "text is required" }

var errFake = fakeError{}

func TestHandlerFailsClosed(t *testing.T) {
	t.Parallel()
	h := mcpserver.NewHandler(mcp.NewServer(&mcp.Implementation{Name: "x"}, nil), mcpserver.HandlerOptions{})
	w := post(h, callBody, nil)
	if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("zero options: %d %q, want 401 with a challenge", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	open := mcpserver.NewHandler(mcp.NewServer(&mcp.Implementation{Name: "x"}, nil), mcpserver.HandlerOptions{AllowUnauthenticated: true})
	if w := post(open, callBody, nil); w.Code == http.StatusUnauthorized {
		t.Error("AllowUnauthenticated still answered 401")
	}
	deny := mcpserver.NewHandler(mcp.NewServer(&mcp.Implementation{Name: "x"}, nil), mcpserver.HandlerOptions{
		AllowUnauthenticated: true, Authenticate: func(*http.Request) bool { return false },
	})
	if w := post(deny, callBody, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("Authenticate refusal with AllowUnauthenticated: %d, want 401", w.Code)
	}
}
