package mcpclient_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpclient"
)

// marker stands for a secret in every part of an address the log must drop.
const marker = "zzmarker"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// checkScrubbed asserts that neither err nor the log holds the marker or err
// the host, and that the log line msg keeps host and cause.
func checkScrubbed(t *testing.T, err error, log, msg, host, cause string) {
	t.Helper()
	if !errors.Is(err, mcpclient.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if s := err.Error(); strings.Contains(s, marker) || strings.Contains(s, host) {
		t.Errorf("error = %s", s)
	}
	for _, want := range []string{msg, host + "/…", cause} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q: %s", want, log)
		}
	}
	if strings.Contains(log, marker) {
		t.Errorf("log holds the marker: %s", log)
	}
}

// refusingServer answers as an MCP server until a request body contains
// method, then drops the connection.
func refusingServer(t *testing.T, method string) *httptest.Server {
	t.Helper()
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "up", Version: "1"}, nil)
		mcp.AddTool(s, &mcp.Tool{Name: "echo"}, func(context.Context, *mcp.CallToolRequest, echoIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
		return s
	}, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || bytes.Contains(body, []byte(method)) {
			panic(http.ErrAbortHandler)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestLogKeepsOnlySchemeAndHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, method, msg string
		call              bool
	}{
		{"connect", `"jsonrpc"`, "mcp connect failed", false},
		{"call", `"tools/call"`, "mcp call failed", true},
	}
	for _, tt := range tests {
		run := func(t *testing.T, p *mcpclient.Pool, s mcpclient.Server) error {
			t.Helper()
			if tt.call {
				_, err := p.Call(t.Context(), "o", s, "echo", []byte(`{"text":"hi"}`))
				return err
			}
			_, err := p.Tools(t.Context(), "o", s)
			return err
		}
		t.Run(tt.name+"/HTTPTransport", func(t *testing.T) {
			t.Parallel()
			ts := refusingServer(t, tt.method)
			var buf syncBuf
			p := httpPool(t, trusted(t, ts.URL), slog.New(slog.NewTextHandler(&buf, nil)))
			s := mcpclient.Server{ID: "web", URL: ts.URL + "/" + marker + "/a'b),c;d%22e?key=" + marker}
			err := run(t, p, s)
			checkScrubbed(t, err, buf.String(), tt.msg, ts.URL, "EOF")
		})
		// HTTPTransport refuses user information; a transport of one's own
		// can carry it.
		t.Run(tt.name+"/user information", func(t *testing.T) {
			t.Parallel()
			ts := refusingServer(t, "no such method")
			u, err := url.Parse(ts.URL)
			if err != nil {
				t.Fatal(err)
			}
			u.User = url.UserPassword(marker, marker)
			u.Path, u.RawQuery = "/"+marker, "key="+marker
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				// Closing the session sends a request without a body.
				if r.Body == nil {
					return http.DefaultTransport.RoundTrip(r)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				if bytes.Contains(body, []byte(tt.method)) {
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				return http.DefaultTransport.RoundTrip(r)
			})}
			var buf syncBuf
			p, err := mcpclient.NewPool(func(_ context.Context, s mcpclient.Server) (mcp.Transport, error) {
				return &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: client, MaxRetries: -1, DisableStandaloneSSE: true}, nil
			}, mcpclient.WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.Close)
			err = run(t, p, mcpclient.Server{ID: "web", URL: u.String()})
			checkScrubbed(t, err, buf.String(), tt.msg, "http://"+u.Host, "connection refused")
		})
	}
}

// A redirect net/http cannot follow is reported with its Location, which may
// be a path alone.
func TestLogDropsRedirectTarget(t *testing.T) {
	t.Parallel()
	for name, location := range map[string]string{
		"path":    "/" + marker + "%zz",
		"address": "https://other.example/" + marker + "%zz",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", location)
				w.WriteHeader(http.StatusTemporaryRedirect)
			}))
			t.Cleanup(ts.Close)
			var buf syncBuf
			p := httpPool(t, trusted(t, ts.URL), slog.New(slog.NewTextHandler(&buf, nil)))
			_, err := p.Tools(t.Context(), "o", mcpclient.Server{ID: "web", URL: ts.URL + "/" + marker})
			checkScrubbed(t, err, buf.String(), "mcp connect failed", ts.URL, "failed to parse Location header")
		})
	}
}
