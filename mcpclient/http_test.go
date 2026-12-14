package mcpclient_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpclient"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// mcpHTTPServer serves an in-process MCP server over streamable HTTP and
// records the Authorization header of every request.
func mcpHTTPServer(t *testing.T, jsonResponse bool, seen *atomic.Value) *httptest.Server {
	t.Helper()
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "http-upstream", Version: "1"}, nil)
		mcp.AddTool(s, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + in.Text}}}, nil, nil
		})
		return s
	}, &mcp.StreamableHTTPOptions{JSONResponse: jsonResponse})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			seen.Store(r.Header.Get("Authorization"))
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func httpPool(t *testing.T, p *netpolicy.Policy, log *slog.Logger, opts ...mcpclient.HTTPOption) *mcpclient.Pool {
	t.Helper()
	pool, err := mcpclient.NewPool(func(_ context.Context, s mcpclient.Server) (mcp.Transport, error) {
		return mcpclient.HTTPTransport(s.URL, s.Headers, p, opts...)
	}, mcpclient.WithLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func trusted(t *testing.T, raw string) *netpolicy.Policy {
	t.Helper()
	p, _, err := netpolicy.TrustedEndpoint(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &p
}

func TestHTTPTransportCallsWithHeaders(t *testing.T) {
	t.Parallel()
	for _, jsonResp := range []bool{false, true} {
		name := "sse"
		if jsonResp {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var seen atomic.Value
			ts := mcpHTTPServer(t, jsonResp, &seen)
			pool := httpPool(t, trusted(t, ts.URL), nil)
			s := mcpclient.Server{ID: "web", URL: ts.URL, Headers: map[string]string{"Authorization": "Bearer abc"}}
			res, err := pool.Call(t.Context(), "o", s, "echo", []byte(`{"text":"hi"}`))
			if err != nil {
				t.Fatal(err)
			}
			if res.Text() != "echo:hi" {
				t.Errorf("text = %q", res.Text())
			}
			if got, _ := seen.Load().(string); got != "Bearer abc" {
				t.Errorf("Authorization = %q", got)
			}
		})
	}
}

func TestHTTPTransportBodyCap(t *testing.T) {
	t.Parallel()
	for _, jsonResp := range []bool{false, true} {
		name := "sse"
		if jsonResp {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ts := mcpHTTPServer(t, jsonResp, nil)
			pool := httpPool(t, trusted(t, ts.URL), nil, mcpclient.WithMaxBody(20))
			_, err := pool.Tools(t.Context(), "o", mcpclient.Server{ID: "web", URL: ts.URL})
			if !errors.Is(err, mcpclient.ErrTooLarge) {
				t.Fatalf("err = %v, want ErrTooLarge", err)
			}
		})
	}
}

func TestHTTPTransportRefusesRedirects(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(target.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	pool := httpPool(t, trusted(t, redirector.URL), nil)
	_, err := pool.Tools(t.Context(), "o", mcpclient.Server{ID: "web", URL: redirector.URL})
	if err == nil {
		t.Fatal("a redirect was followed")
	}
	if hits.Load() != 0 {
		t.Errorf("redirect target was reached %d times", hits.Load())
	}
}

func TestHTTPTransportEgressPolicy(t *testing.T) {
	t.Parallel()
	ts := mcpHTTPServer(t, false, nil)
	u, _ := url.Parse(ts.URL)

	// The URL check refuses plain http with the zero policy, up front.
	_, err := mcpclient.HTTPTransport(ts.URL, nil, nil)
	if !errors.Is(err, mcpclient.ErrDenied) || !errors.Is(err, netpolicy.ErrScheme) {
		t.Errorf("zero policy: %v", err)
	}
	// A host name passes the URL check but resolves to loopback: refused
	// at dial time, reported without the address.
	allowHTTP := &netpolicy.Policy{AllowHTTP: func(string) bool { return true }}
	pool := httpPool(t, allowHTTP, nil)
	_, err = pool.Tools(t.Context(), "o", mcpclient.Server{ID: "web", Slug: "web", URL: "http://localhost:" + u.Port()})
	if !errors.Is(err, mcpclient.ErrDenied) {
		t.Fatalf("err = %v, want ErrDenied", err)
	}
	if strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), u.Port()) {
		t.Errorf("error leaks the address: %v", err)
	}
}

func TestHTTPTransportInvalidOptions(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]mcpclient.HTTPOption{"body": mcpclient.WithMaxBody(0), "header timeout": mcpclient.WithHeaderTimeout(0)} {
		if _, err := mcpclient.HTTPTransport("https://example.com/mcp", nil, nil, o); !errors.Is(err, mcpclient.ErrInvalidOption) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := mcpclient.HTTPTransport("https://u:p@example.com/mcp", nil, nil); !errors.Is(err, mcpclient.ErrDenied) || strings.Contains(err.Error(), "p@") {
		t.Errorf("userinfo: %v", err)
	}
	if _, err := mcpclient.HTTPTransport("::bad", nil, nil); !errors.Is(err, mcpclient.ErrDenied) {
		t.Errorf("unparsable: %v", err)
	}
	if _, err := mcpclient.HTTPTransport("https://example.com/mcp", map[string]string{"X": "y"}, nil, mcpclient.WithMaxBody(1), mcpclient.WithHeaderTimeout(1)); err != nil {
		t.Errorf("valid: %v", err)
	}
}

// syncBuffer is a log destination safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestHeaderValuesNeverLeak(t *testing.T) {
	t.Parallel()
	const secret = "Bearer s3cr3t-token-value"
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A hostile or careless upstream echoes the credential back.
		http.Error(w, "bad credential "+r.Header.Get("Authorization"), http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	good := mcpHTTPServer(t, false, nil)
	u, _ := url.Parse(good.URL)

	tests := []struct {
		name string
		url  string
		pol  *netpolicy.Policy
	}{
		{"upstream error body", failing.URL, trusted(t, failing.URL)},
		{"egress refused", "http://localhost:" + u.Port(), &netpolicy.Policy{AllowHTTP: func(string) bool { return true }}},
		{"url refused", good.URL, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs syncBuffer
			log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			pool := httpPool(t, tc.pol, log)
			s := mcpclient.Server{ID: "web", URL: tc.url, Headers: map[string]string{"Authorization": secret}}
			_, err := pool.Tools(t.Context(), "o", s)
			if err == nil {
				t.Fatal("want an error")
			}
			if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(logs.String(), "s3cr3t") {
				t.Errorf("credential leaked: err=%q log=%q", err, logs.String())
			}
		})
	}
}

func TestNilPoolIsSafe(t *testing.T) {
	t.Parallel()
	var p *mcpclient.Pool
	p.Close()
	p.CloseWhere(func(mcpclient.Key) bool { return true })
	if p.Sessions() != 0 {
		t.Error("nil pool has sessions")
	}
}
