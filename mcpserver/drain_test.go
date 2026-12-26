package mcpserver_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/httpserver"
	"github.com/aurimasniekis/go-x/mcpserver"
)

const protocolVersion = "2026-07-28"

// mcpPost builds a POST of one request of the protocol version that has
// subscriptions/listen.
func mcpPost(ctx context.Context, t *testing.T, url, method, name, params string) *http.Request {
	t.Helper()
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"` + protocolVersion +
		`","io.modelcontextprotocol/clientCapabilities":{}}`
	body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{` + params + "," + meta + "}}"
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Mcp-Protocol-Version", protocolVersion)
	r.Header.Set("Mcp-Method", method)
	if name != "" {
		r.Header.Set("Mcp-Name", name)
	}
	return r
}

// listen opens a subscription and returns once the server has acknowledged
// it; the reader holds the rest of the stream.
func listen(ctx context.Context, t *testing.T, url string) *bufio.Reader {
	t.Helper()
	r := mcpPost(ctx, t, url, "subscriptions/listen", "", `"notifications":{"toolsListChanged":true}`)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("status %d, no acknowledgment: %q: %v", resp.StatusCode, line, err)
		}
		if strings.Contains(line, "notifications/subscriptions/acknowledged") {
			return br
		}
	}
}

// runGroup serves h on loopback in an httpserver group. stop starts the
// shutdown; done receives the result of Run.
func runGroup(t *testing.T, h http.Handler) (url string, stop context.CancelFunc, done <-chan error) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Longer than the test's own deadline, so only draining ends a stream.
	g := &httpserver.Group{ShutdownTimeout: time.Hour}
	g.AddListener("mcp", httpserver.New(h, httpserver.Config{WriteTimeout: -1}), ln)
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan error, 1)
	go func() { ran <- g.Run(ctx) }()
	return "http://" + ln.Addr().String(), cancel, ran
}

func TestDrainEndsListen(t *testing.T) {
	t.Parallel()
	options := mcpserver.HandlerOptions{AllowUnauthenticated: true}
	tests := []struct {
		name    string
		handler func(t *testing.T, call mcp.ToolHandler) http.Handler
	}{
		{"Server.Handler", func(t *testing.T, call mcp.ToolHandler) http.Handler {
			t.Helper()
			s, err := mcpserver.New(nil, nil, mcpserver.InProcess(http.NotFoundHandler()))
			if err != nil {
				t.Fatal(err)
			}
			s.MCP().AddTool(&mcp.Tool{Name: "slow", InputSchema: map[string]any{"type": "object"}}, call)
			return s.Handler(options)
		}},
		{"NewHandler", func(_ *testing.T, call mcp.ToolHandler) http.Handler {
			srv := mcp.NewServer(&mcp.Implementation{Name: "typed"}, nil)
			srv.AddTool(&mcp.Tool{Name: "slow", InputSchema: map[string]any{"type": "object"}}, call)
			return mcpserver.NewHandler(srv, options)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			started, release := make(chan struct{}), make(chan struct{})
			h := tc.handler(t, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
				text := "finished"
				if ctx.Err() != nil {
					text = "canceled"
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
			})
			url, stop, done := runGroup(t, h)
			stream := listen(t.Context(), t, url)

			answer := make(chan string, 1)
			req := mcpPost(t.Context(), t, url, "tools/call", "slow", `"name":"slow","arguments":{}`)
			go func() {
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					answer <- err.Error()
					return
				}
				defer func() { _ = resp.Body.Close() }()
				b, err := io.ReadAll(resp.Body)
				if err != nil {
					answer <- err.Error()
					return
				}
				answer <- string(b)
			}()
			<-started
			stop()

			// The stream ends, with the result of a completed subscription,
			// while the tool call is still running.
			rest, err := io.ReadAll(stream)
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			if !strings.Contains(string(rest), `"result"`) {
				t.Errorf("listen ended without a result: %q", rest)
			}
			close(release)
			if got := <-answer; !strings.Contains(got, "finished") {
				t.Errorf("tools/call answered %q", got)
			}
			if err := <-done; err != nil {
				t.Errorf("Run = %v", err)
			}
		})
	}
}

func TestDisconnectEndsListen(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		serve func(t *testing.T, h http.Handler) string
	}{
		{"in a group", func(t *testing.T, h http.Handler) string {
			t.Helper()
			url, stop, done := runGroup(t, h)
			t.Cleanup(func() {
				stop()
				if err := <-done; err != nil {
					t.Errorf("Run = %v", err)
				}
			})
			return url
		}},
		{"outside a group", func(t *testing.T, h http.Handler) string {
			t.Helper()
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			return srv.URL
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := mcp.NewServer(&mcp.Implementation{Name: "typed"}, nil)
			srv.AddTool(&mcp.Tool{Name: "x", InputSchema: map[string]any{"type": "object"}}, nil)
			ended := make(chan struct{})
			// Added before NewHandler, so it runs inside the drain middleware.
			srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
				return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
					if method == "subscriptions/listen" {
						defer close(ended)
					}
					return next(ctx, method, req)
				}
			})
			url := tc.serve(t, mcpserver.NewHandler(srv, mcpserver.HandlerOptions{AllowUnauthenticated: true}))
			ctx, disconnect := context.WithCancel(t.Context())
			listen(ctx, t, url)
			disconnect()
			<-ended // the test times out if the disconnect does not end it
		})
	}
}
