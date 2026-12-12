package netpolicy_test

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// allowAnyHTTP lets tests talk plain http to httptest servers.
func allowAnyHTTP(string) bool { return true }

func assertNoSecrets(t *testing.T, err error) {
	t.Helper()
	for _, secret := range []string{"alice", "hunter2", "token", "s3cret", "/hook"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error %q contains %q", err, secret)
		}
	}
}

func newServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func TestPolicyClientRefusesLoopback(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "ok")
	})

	tests := []struct {
		name    string
		policy  netpolicy.Policy
		blocked bool
	}{
		{"zero policy", netpolicy.Policy{}, true},
		{"allow private", netpolicy.Policy{AllowPrivate: true}, false},
		{"allow prefix", netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}, false},
		{"allow other prefix", netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.policy.Client(5 * time.Second)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := c.Do(req)
			if tc.blocked {
				if err == nil {
					_ = resp.Body.Close()
					t.Fatal("request to loopback succeeded, want ErrBlockedAddress")
				}
				if !errors.Is(err, netpolicy.ErrBlockedAddress) {
					t.Fatalf("Do = %v, want ErrBlockedAddress", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Do = %v, want success", err)
			}
			_ = resp.Body.Close()
		})
	}
	t.Cleanup(func() {
		if got := hits.Load(); got != 2 {
			t.Errorf("server saw %d requests, want 2", got)
		}
	})
}

func TestPolicyClientIgnoresProxyEnvironment(t *testing.T) {
	// No t.Parallel: t.Setenv changes the process environment.
	t.Setenv("HTTP_PROXY", "http://proxy.example:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	t.Setenv("NO_PROXY", "")

	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "direct") })
	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	f, err := p.Fetch(t.Context(), p.Client(5*time.Second), srv.URL, 0)
	if err != nil {
		t.Fatalf("Fetch = %v, want direct connection", err)
	}
	if string(f.Body) != "direct" {
		t.Fatalf("body = %q, want %q", f.Body, "direct")
	}
}

func TestPolicyClientDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	var followed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("/target", func(http.ResponseWriter, *http.Request) { followed.Store(true) })
	srv := newServer(t, mux.ServeHTTP)

	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	c := p.Client(5 * time.Second)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/start", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("Do = %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("Client status = %d, want 302 returned as is", resp.StatusCode)
	}

	// Fetch refuses redirects even with a client that follows them.
	for _, c := range []*http.Client{c, nil, http.DefaultClient} {
		_, err = p.Fetch(t.Context(), c, srv.URL+"/start", 0)
		var se *netpolicy.StatusError
		if !errors.As(err, &se) || se.StatusCode != http.StatusFound {
			t.Errorf("Fetch = %v, want StatusError 302", err)
		}
	}
	if followed.Load() {
		t.Error("redirect target was requested")
	}
}

func TestPolicyFetchMaxInt64Limit(t *testing.T) {
	t.Parallel()

	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello"))
	})
	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	f, err := p.Fetch(t.Context(), p.Client(5*time.Second), srv.URL, math.MaxInt64)
	if err != nil {
		t.Fatalf("Fetch = %v", err)
	}
	if string(f.Body) != "hello" {
		t.Fatalf("Fetch body = %q, want %q", f.Body, "hello")
	}
}

func TestPolicyFetchBodyLimit(t *testing.T) {
	t.Parallel()

	const limit = 16
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.URL.Query().Get("n"))
		if err != nil {
			http.Error(w, "bad n", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Has("chunked") {
			w.Header().Set("Content-Type", "text/plain")
			for range n {
				_, _ = w.Write([]byte("x"))
				_ = http.NewResponseController(w).Flush() // a failed flush only merges chunks
			}
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(n))
		_, _ = w.Write([]byte(strings.Repeat("x", n)))
	})
	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	c := p.Client(5 * time.Second)

	tests := []struct {
		name    string
		query   string
		tooBig  bool
		wantLen int
	}{
		{"empty", "n=0", false, 0},
		{"at limit", "n=16", false, 16},
		{"over limit by one", "n=17", true, 0},
		{"far over limit", "n=100000", true, 0},
		{"chunked at limit", "n=16&chunked", false, 16},
		{"chunked over limit", "n=17&chunked", true, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := p.Fetch(t.Context(), c, srv.URL+"/?"+tc.query, limit)
			if tc.tooBig {
				if !errors.Is(err, netpolicy.ErrTooLarge) {
					t.Fatalf("Fetch = %v, want ErrTooLarge", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Fetch = %v", err)
			}
			if len(f.Body) != tc.wantLen || f.StatusCode != http.StatusOK {
				t.Fatalf("Fetch = %d bytes, status %d; want %d bytes, 200", len(f.Body), f.StatusCode, tc.wantLen)
			}
		})
	}
}

func TestPolicyFetchDefaultLimit(t *testing.T) {
	t.Parallel()

	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, netpolicy.DefaultMaxBytes+1))
	})
	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	if _, err := p.Fetch(t.Context(), nil, srv.URL, 0); !errors.Is(err, netpolicy.ErrTooLarge) {
		t.Fatalf("Fetch = %v, want ErrTooLarge", err)
	}
}

func TestPolicyFetchErrors(t *testing.T) {
	t.Parallel()

	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hook" {
			http.Error(w, "nope", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})
	open := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	strict := netpolicy.Policy{AllowHTTP: allowAnyHTTP}

	tests := []struct {
		name   string
		policy netpolicy.Policy
		cancel bool
		url    string
		want   error
		status int
	}{
		{"unparsable", open, false, "https://idp.example.com/%zz?token=s3cret", netpolicy.ErrInvalidURL, 0},
		{"control character", open, false, "https://idp.example.com/\x7f?token=s3cret", netpolicy.ErrInvalidURL, 0},
		{"scheme", netpolicy.Policy{}, false, srv.URL + "/hook?token=s3cret", netpolicy.ErrScheme, 0},
		{"user info", open, false, "http://alice:hunter2@" + strings.TrimPrefix(srv.URL, "http://") + "/hook", netpolicy.ErrInvalidURL, 0},
		{"blocked at dial", strict, false, srv.URL + "/hook?token=s3cret", netpolicy.ErrBlockedAddress, 0},
		{"status", open, false, srv.URL + "/hook?token=s3cret", nil, http.StatusForbidden},
		{"canceled", open, true, srv.URL + "/hook?token=s3cret", context.Canceled, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tc.cancel {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			_, err := tc.policy.Fetch(ctx, tc.policy.Client(5*time.Second), tc.url, 0)
			if err == nil {
				t.Fatal("Fetch succeeded, want an error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Fetch = %v, want %v", err, tc.want)
			}
			if tc.status != 0 {
				var se *netpolicy.StatusError
				if !errors.As(err, &se) || se.StatusCode != tc.status {
					t.Fatalf("Fetch = %v, want StatusError %d", err, tc.status)
				}
			}
			assertNoSecrets(t, err)
		})
	}
}

func TestPolicyFetchTLS(t *testing.T) {
	t.Parallel()

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "secure")
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the untrusting handshake fails on purpose
	srv.StartTLS()
	t.Cleanup(srv.Close)

	untrusting := netpolicy.Policy{AllowPrivate: true}
	if _, err := untrusting.Fetch(t.Context(), nil, srv.URL, 0); err == nil {
		t.Fatal("Fetch trusted a certificate outside the system roots")
	}

	trusting := netpolicy.Policy{AllowPrivate: true, ExtraRoots: []*x509.Certificate{srv.Certificate()}}
	f, err := trusting.Fetch(t.Context(), nil, srv.URL, 0)
	if err != nil {
		t.Fatalf("Fetch with ExtraRoots = %v", err)
	}
	if string(f.Body) != "secure" {
		t.Fatalf("body = %q, want %q", f.Body, "secure")
	}
}

func TestPolicyClientConcurrent(t *testing.T) {
	t.Parallel()

	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	c := p.Client(5 * time.Second)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				if _, err := p.Fetch(t.Context(), c, srv.URL, 0); err != nil {
					t.Errorf("Fetch = %v", err)
					return
				}
				if err := p.CheckAddr(netip.MustParseAddr("10.0.0.1")); err != nil {
					t.Errorf("CheckAddr = %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}
