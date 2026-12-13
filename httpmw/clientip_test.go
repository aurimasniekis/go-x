package httpmw_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

func testResolver(tb testing.TB) httpmw.Resolver {
	tb.Helper()
	trusted, err := httpmw.ParsePrefixes("10.0.0.0/8", "2001:db8:ffff::/48")
	if err != nil {
		tb.Fatal(err)
	}
	edge, err := httpmw.ParsePrefixes("198.51.100.0/24")
	if err != nil {
		tb.Fatal(err)
	}
	return httpmw.Resolver{Trusted: trusted, Cloudflare: edge}
}

func TestResolverResolve(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		remote string
		xff    []string
		cf     []string
		want   string
	}{
		{name: "untrusted peer, no header", remote: "203.0.113.7:5000", want: "203.0.113.7"},
		{name: "untrusted peer spoofs XFF", remote: "203.0.113.7:5000", xff: []string{"192.0.2.1"}, want: "203.0.113.7"},
		{name: "untrusted peer spoofs trusted XFF", remote: "203.0.113.7:5000", xff: []string{"10.0.0.9"}, want: "203.0.113.7"},
		{name: "trusted peer, no header", remote: "10.0.0.1:5000", want: "10.0.0.1"},
		{name: "trusted peer, one entry", remote: "10.0.0.1:5000", xff: []string{"203.0.113.7"}, want: "203.0.113.7"},
		{name: "client-supplied left entries ignored", remote: "10.0.0.1:5000", xff: []string{"192.0.2.66, 203.0.113.7"}, want: "203.0.113.7"},
		{name: "trusted hops skipped", remote: "10.0.0.1:5000", xff: []string{"192.0.2.66, 203.0.113.7, 10.0.0.3, 10.0.0.2"}, want: "203.0.113.7"},
		{name: "all hops trusted gives left-most", remote: "10.0.0.1:5000", xff: []string{"10.0.0.3, 10.0.0.2"}, want: "10.0.0.3"},
		{name: "second header line is read", remote: "10.0.0.1:5000", xff: []string{"192.0.2.66", "203.0.113.7"}, want: "203.0.113.7"},
		{name: "spoofed first line cannot hide appended line", remote: "10.0.0.1:5000", xff: []string{"192.0.2.66, 10.0.0.5", "203.0.113.7"}, want: "203.0.113.7"},
		{name: "walk crosses header lines", remote: "10.0.0.1:5000", xff: []string{"203.0.113.7", "10.0.0.2"}, want: "203.0.113.7"},
		{name: "malformed right-most entry keeps peer", remote: "10.0.0.1:5000", xff: []string{"203.0.113.7, unknown"}, want: "10.0.0.1"},
		{name: "malformed entry keeps last valid hop", remote: "10.0.0.1:5000", xff: []string{"203.0.113.7, junk, 10.0.0.2"}, want: "10.0.0.2"},
		{name: "empty entry ends walk", remote: "10.0.0.1:5000", xff: []string{"203.0.113.7,,"}, want: "10.0.0.1"},
		{name: "empty header line ends walk", remote: "10.0.0.1:5000", xff: []string{"203.0.113.7", ""}, want: "10.0.0.1"},
		{name: "spaces and tabs trimmed", remote: "10.0.0.1:5000", xff: []string{" 192.0.2.66 ,\t203.0.113.7\t"}, want: "203.0.113.7"},
		{name: "entry with port", remote: "10.0.0.1:5000", xff: []string{"203.0.113.7:4711"}, want: "203.0.113.7"},
		{name: "IPv6 entry with port", remote: "10.0.0.1:5000", xff: []string{"[2001:db8::7]:443"}, want: "2001:db8::7"},
		{name: "bracketed IPv6 entry", remote: "10.0.0.1:5000", xff: []string{"[2001:db8::7]"}, want: "2001:db8::7"},
		{name: "zone dropped", remote: "10.0.0.1:5000", xff: []string{"fe80::1%eth0"}, want: "fe80::1"},
		{name: "mapped entry unmapped", remote: "10.0.0.1:5000", xff: []string{"::ffff:203.0.113.7"}, want: "203.0.113.7"},
		{name: "mapped trusted entry is trusted", remote: "10.0.0.1:5000", xff: []string{"203.0.113.7, ::ffff:10.0.0.2"}, want: "203.0.113.7"},
		{name: "mapped peer is trusted", remote: "[::ffff:10.0.0.1]:5000", xff: []string{"203.0.113.7"}, want: "203.0.113.7"},
		{name: "IPv6 trusted peer", remote: "[2001:db8:ffff::1]:5000", xff: []string{"2001:db8::7"}, want: "2001:db8::7"},
		{name: "IPv6 untrusted peer", remote: "[2001:db8::9]:5000", xff: []string{"192.0.2.1"}, want: "2001:db8::9"},
		{name: "peer without port", remote: "203.0.113.7", want: "203.0.113.7"},
		{name: "unparsable peer", remote: "pipe", xff: []string{"203.0.113.7"}, want: "invalid IP"},
		{name: "empty peer", remote: "", want: "invalid IP"},
		{name: "cloudflare edge peer", remote: "198.51.100.4:5000", cf: []string{"203.0.113.9"}, want: "203.0.113.9"},
		{name: "cloudflare edge behind trusted proxy", remote: "10.0.0.1:5000", xff: []string{"203.0.113.9, 198.51.100.4"}, cf: []string{"203.0.113.9"}, want: "203.0.113.9"},
		{name: "cloudflare header with port", remote: "198.51.100.4:5000", cf: []string{"[2001:db8::9]:1"}, want: "2001:db8::9"},
		{name: "cloudflare header from non-edge ignored", remote: "203.0.113.7:5000", cf: []string{"192.0.2.1"}, want: "203.0.113.7"},
		{name: "cloudflare header from trusted proxy ignored", remote: "10.0.0.1:5000", cf: []string{"192.0.2.1"}, want: "10.0.0.1"},
		{name: "cloudflare edge without header", remote: "198.51.100.4:5000", want: "198.51.100.4"},
		{name: "cloudflare edge with bad header", remote: "198.51.100.4:5000", cf: []string{"nope"}, want: "198.51.100.4"},
		{name: "cloudflare edge with two headers", remote: "198.51.100.4:5000", cf: []string{"192.0.2.1", "203.0.113.9"}, want: "198.51.100.4"},
		{name: "cloudflare edge XFF not walked", remote: "198.51.100.4:5000", xff: []string{"192.0.2.1"}, want: "198.51.100.4"},
	}
	rs := testResolver(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRequest(t, http.MethodGet, "/", nil)
			r.RemoteAddr = tt.remote
			for _, v := range tt.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			for _, v := range tt.cf {
				r.Header.Add("CF-Connecting-IP", v)
			}
			if got := rs.Resolve(r).String(); got != tt.want {
				t.Errorf("Resolve = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestResolverZeroValue(t *testing.T) {
	t.Parallel()
	r := newRequest(t, http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	r.Header.Set("CF-Connecting-IP", "203.0.113.8")
	if got := (httpmw.Resolver{}).Resolve(r); got != netip.MustParseAddr("10.0.0.1") {
		t.Errorf("zero Resolver = %s, want the peer", got)
	}
}

func TestResolverMiddleware(t *testing.T) {
	t.Parallel()
	var got netip.Addr
	h := testResolver(t).Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = httpmw.ClientIPFrom(r.Context())
	}))
	r := newRequest(t, http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if got != netip.MustParseAddr("203.0.113.7") {
		t.Errorf("ClientIPFrom = %s, want 203.0.113.7", got)
	}
}

func TestClientIPContext(t *testing.T) {
	t.Parallel()
	if got := httpmw.ClientIPFrom(t.Context()); got.IsValid() {
		t.Errorf("ClientIPFrom(empty) = %s, want invalid", got)
	}
	a := netip.MustParseAddr("192.0.2.1")
	if got := httpmw.ClientIPFrom(httpmw.WithClientIP(t.Context(), a)); got != a {
		t.Errorf("ClientIPFrom = %s, want %s", got, a)
	}
}

func TestParsePrefixes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      []string
		want    []string
		wantErr bool
	}{
		{name: "none", in: nil, want: []string{}},
		{name: "cidrs", in: []string{"10.0.0.0/8", "2001:db8::/32"}, want: []string{"10.0.0.0/8", "2001:db8::/32"}},
		{name: "masked", in: []string{"10.1.2.3/8"}, want: []string{"10.0.0.0/8"}},
		{name: "single addresses", in: []string{"192.0.2.10", "2001:db8::1"}, want: []string{"192.0.2.10/32", "2001:db8::1/128"}},
		{name: "trimmed and empty skipped", in: []string{" 10.0.0.0/8 ", "", "  "}, want: []string{"10.0.0.0/8"}},
		{name: "mapped prefix", in: []string{"::ffff:10.0.0.0/104"}, want: []string{"10.0.0.0/8"}},
		{name: "mapped address", in: []string{"::ffff:192.0.2.1"}, want: []string{"192.0.2.1/32"}},
		{name: "short mapped prefix stays IPv6", in: []string{"::ffff:0.0.0.0/90"}, want: []string{"::ffc0:0:0/90"}},
		{name: "hostname", in: []string{"proxy.example.com"}, wantErr: true},
		{name: "bad bits", in: []string{"10.0.0.0/33"}, wantErr: true},
		{name: "zone", in: []string{"fe80::1%eth0"}, wantErr: true},
		{name: "second entry bad", in: []string{"10.0.0.0/8", "x"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := httpmw.ParsePrefixes(tt.in...)
			if tt.wantErr {
				if !errors.Is(err, httpmw.ErrInvalidPrefix) {
					t.Fatalf("err = %v, want ErrInvalidPrefix", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i].String() != tt.want[i] {
					t.Errorf("[%d] = %s, want %s", i, got[i], tt.want[i])
				}
			}
		})
	}
}
