package netpolicy_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

func get(ctx context.Context, t *testing.T, c *http.Client, target string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	return c.Do(req)
}

func TestStreamingClientOutlastsTotalTimeout(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "first,")
		_ = http.NewResponseController(w).Flush()
		<-release
		_, _ = io.WriteString(w, "second")
	})
	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}

	// The streaming client gets its first chunk, then waits.
	sresp, err := get(t.Context(), t, p.StreamingClient(time.Minute), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sresp.Body.Close() }()
	buf := make([]byte, 6)
	if _, err := io.ReadFull(sresp.Body, buf); err != nil || string(buf) != "first," {
		t.Fatalf("first chunk = %q, %v", buf, err)
	}

	// A normal client with a short total timeout gives up on the same
	// handler while the stream is still open: the stream outlasts it.
	nresp, err := get(t.Context(), t, p.Client(50*time.Millisecond), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(nresp.Body)
	_ = nresp.Body.Close()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("normal client read error = %v, want deadline exceeded", err)
	}

	close(release)
	rest, err := io.ReadAll(sresp.Body)
	if err != nil || string(rest) != "second" {
		t.Fatalf("rest = %q, %v", rest, err)
	}
}

func TestStreamingClientHeaderTimeout(t *testing.T) {
	t.Parallel()

	done := make(chan struct{})
	srv := newServer(t, func(http.ResponseWriter, *http.Request) { <-done })
	t.Cleanup(func() { close(done) })
	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	resp, err := get(t.Context(), t, p.StreamingClient(20*time.Millisecond), srv.URL)
	if err == nil {
		_ = resp.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("err = %v, want header timeout", err)
	}
}

func TestStreamingClientDefaultsAndPolicy(t *testing.T) {
	t.Parallel()

	c := netpolicy.Policy{}.StreamingClient(0)
	if c.Timeout != 0 {
		t.Errorf("Timeout = %v, want 0", c.Timeout)
	}
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	zresp, err := get(t.Context(), t, c, srv.URL)
	if err == nil {
		_ = zresp.Body.Close()
	}
	if !errors.Is(err, netpolicy.ErrBlockedAddress) {
		t.Errorf("zero policy err = %v, want ErrBlockedAddress", err)
	}
	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: allowAnyHTTP}
	resp, err := get(t.Context(), t, p.StreamingClient(0), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("status = %d, want redirect returned as is", resp.StatusCode)
	}
}

func TestTransportAndDialControl(t *testing.T) {
	t.Parallel()

	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	tests := []struct {
		name    string
		policy  netpolicy.Policy
		blocked bool
	}{
		{"zero policy", netpolicy.Policy{}, true},
		{"allow private", netpolicy.Policy{AllowPrivate: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Transport.
			c := &http.Client{Transport: tt.policy.Transport(0)}
			resp, err := get(t.Context(), t, c, srv.URL)
			if tt.blocked != errors.Is(err, netpolicy.ErrBlockedAddress) {
				t.Errorf("Transport err = %v, blocked want %v", err, tt.blocked)
			}
			if err == nil {
				_ = resp.Body.Close()
			}

			// DialControl on a caller's own dialer.
			d := &net.Dialer{Control: tt.policy.DialControl()}
			conn, err := d.DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
			if tt.blocked != errors.Is(err, netpolicy.ErrBlockedAddress) {
				t.Errorf("DialControl err = %v, blocked want %v", err, tt.blocked)
			}
			if err == nil {
				_ = conn.Close()
			}
		})
	}
}

func TestDialControlRefusals(t *testing.T) {
	t.Parallel()

	ctl := netpolicy.Policy{}.DialControl()
	for _, tt := range []struct{ name, network, addr string }{
		{"unix", "unix", "/tmp/x"},
		{"unparsable", "tcp", "not-an-address"},
		{"private", "tcp4", "10.0.0.1:80"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := ctl(tt.network, tt.addr, nil); !errors.Is(err, netpolicy.ErrBlockedAddress) {
				t.Errorf("err = %v, want ErrBlockedAddress", err)
			}
		})
	}
	if err := ctl("tcp", "93.184.216.34:443", nil); err != nil {
		t.Errorf("public address: %v", err)
	}
}

func TestTrustedEndpoint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		wantErr error
	}{
		{"loopback http", "http://127.0.0.1:9000/api", nil},
		{"localhost", "http://localhost:9000", nil},
		{"https name", "https://gateway.example.com/", nil},
		{"ipv6", "http://[::1]:8080", nil},
		{"ftp", "ftp://127.0.0.1/", netpolicy.ErrScheme},
		{"userinfo", "http://u:p@127.0.0.1/", netpolicy.ErrInvalidURL},
		{"query", "http://127.0.0.1/?token=x", netpolicy.ErrInvalidURL},
		{"fragment", "http://127.0.0.1/#x", netpolicy.ErrInvalidURL},
		{"no host", "http:///x", netpolicy.ErrInvalidURL},
		{"bad port", "http://127.0.0.1:0/", netpolicy.ErrInvalidURL},
		{"garbage", "http://[::1", netpolicy.ErrInvalidURL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, u, err := netpolicy.TrustedEndpoint(tt.raw)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err == nil && (u == nil || p.CheckURL(u) != nil) {
				t.Errorf("configured URL refused by its own policy: %v", p.CheckURL(u))
			}
		})
	}
}

func TestTrustedEndpointScope(t *testing.T) {
	t.Parallel()

	var redirected bool
	other := newServer(t, func(http.ResponseWriter, *http.Request) { redirected = true })
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})
	p, base, err := netpolicy.TrustedEndpoint(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := p.Client(5 * time.Second)

	resp, err := get(t.Context(), t, c, base.String())
	if err != nil {
		t.Fatalf("configured endpoint: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = get(t.Context(), t, c, base.String()+"/redirect")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || redirected {
		t.Errorf("redirect: status %d, followed %v", resp.StatusCode, redirected)
	}

	// Other hosts: plain http elsewhere, other private and loopback addresses.
	for _, target := range []string{"http://example.com/", "https://10.0.0.1/", "http://127.0.0.2:1/"} {
		u, _ := base.Parse(target)
		if err := p.CheckURL(u); err == nil && p.CheckAddr(netip.MustParseAddr(u.Hostname())) == nil {
			t.Errorf("%s allowed", target)
		}
	}
	if err := p.CheckAddr(netip.MustParseAddr("127.0.0.2")); err == nil {
		t.Error("other loopback address allowed for an IP-literal endpoint")
	}

	lp, _, err := netpolicy.TrustedEndpoint("http://localhost:1")
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]bool{"127.0.0.5": true, "::1": true, "10.0.0.1": false, "169.254.169.254": false} {
		if got := lp.CheckAddr(netip.MustParseAddr(addr)) == nil; got != want {
			t.Errorf("localhost profile CheckAddr(%s) = %v, want %v", addr, got, want)
		}
	}
	if err := lp.CheckURL(mustURL(t, "http://LOCALHOST:2/")); err != nil {
		t.Errorf("case-insensitive host: %v", err)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
