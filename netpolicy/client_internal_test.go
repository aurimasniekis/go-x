package netpolicy

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"testing"
	"time"
)

// fakeResolver returns a resolver that answers every A query with addr
// and every other query with no records, served in process over net.Pipe:
// no network and no system resolver. It stands in for an attacker's DNS
// server that points a public-looking name at an internal address.
func fakeResolver(t *testing.T, addr netip.Addr) *net.Resolver {
	t.Helper()
	return &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go serveDNS(server, addr)
			return client, nil
		},
	}
}

// serveDNS answers DNS-over-stream queries (2-byte length prefix) on conn
// until it is closed.
func serveDNS(conn net.Conn, addr netip.Addr) {
	defer func() { _ = conn.Close() }()
	for {
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		query := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}
		resp := dnsAnswer(query, addr)
		if resp == nil {
			return
		}
		out := binary.BigEndian.AppendUint16(nil, uint16(len(resp)))
		if _, err := conn.Write(append(out, resp...)); err != nil {
			return
		}
	}
}

// dnsAnswer builds the response to a single-question query.
func dnsAnswer(query []byte, addr netip.Addr) []byte {
	if len(query) < 12 {
		return nil
	}
	// Skip the question name to find QTYPE.
	i := 12
	for i < len(query) && query[i] != 0 {
		i += int(query[i]) + 1
	}
	end := i + 5 // zero label, QTYPE, QCLASS
	if end > len(query) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(query[i+1:])

	resp := append([]byte(nil), query[:2]...)               // ID
	resp = append(resp, 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0) // response, RD, RA; 1 question
	resp = append(resp, query[12:end]...)                   // the question
	if qtype == 1 && addr.Is4() {                           // A
		resp[7] = 1                                                  // ANCOUNT
		resp = append(resp, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4) // name pointer, A, IN, TTL 60, length 4
		ip := addr.As4()
		resp = append(resp, ip[:]...)
	}
	return resp
}

func TestClientChecksResolvedAddress(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "internal")
	}))
	t.Cleanup(srv.Close)
	tcpAddr, ok := srv.Listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %T", srv.Listener.Addr())
	}
	port := tcpAddr.Port

	// The URL names a public-looking host; only the resolver knows it
	// points at loopback.
	target := (&url.URL{Scheme: "http", Host: net.JoinHostPort("rebind.example", strconv.Itoa(port)), Path: "/"}).String()
	allowHTTP := func(string) bool { return true }

	tests := []struct {
		name    string
		policy  Policy
		blocked bool
	}{
		{"zero policy", Policy{AllowHTTP: allowHTTP}, true},
		{"allow private", Policy{AllowHTTP: allowHTTP, AllowPrivate: true}, false},
		{"private prefix", Policy{AllowHTTP: allowHTTP, PrivatePrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}, false},
		{"other private prefix", Policy{AllowHTTP: allowHTTP, PrivatePrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := url.Parse(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.policy.CheckURL(u); err != nil {
				t.Fatalf("CheckURL = %v; host names must pass and be checked at dial time", err)
			}
			c := &http.Client{
				Transport:     tc.policy.transport(fakeResolver(t, netip.MustParseAddr("127.0.0.1")), 5*time.Second),
				CheckRedirect: noRedirects,
			}
			f, err := tc.policy.Fetch(t.Context(), c, target, 0)
			if tc.blocked {
				if !errors.Is(err, ErrBlockedAddress) {
					t.Fatalf("Fetch = %v, want ErrBlockedAddress", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Fetch = %v", err)
			}
			if string(f.Body) != "internal" {
				t.Fatalf("body = %q", f.Body)
			}
		})
	}
}

// A name that resolves to the metadata service is refused at dial time,
// however wide PrivatePrefixes is.
func TestClientPrivatePrefixesNeverReachMetadata(t *testing.T) {
	t.Parallel()

	p := Policy{
		AllowHTTP:       func(string) bool { return true },
		PrivatePrefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")},
	}
	c := &http.Client{Transport: p.transport(fakeResolver(t, netip.MustParseAddr("169.254.169.254")), 5*time.Second)}
	_, err := p.Fetch(t.Context(), c, "http://rebind.example/", 0)
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("Fetch = %v, want ErrBlockedAddress", err)
	}
}

func TestTransportSettings(t *testing.T) {
	t.Parallel()

	tr, ok := Policy{}.Client(0).Transport.(*http.Transport)
	if !ok {
		t.Fatal("Client transport is not an *http.Transport")
	}
	if tr.Proxy != nil {
		t.Error("transport uses a proxy")
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Error("transport does not require TLS 1.2")
	}
	if tr.TLSClientConfig.RootCAs != nil {
		t.Error("transport replaces system roots without ExtraRoots")
	}
	if tr.MaxResponseHeaderBytes != maxHeaderBytes {
		t.Errorf("MaxResponseHeaderBytes = %d", tr.MaxResponseHeaderBytes)
	}
	if c := (Policy{}).Client(0); c.Timeout != DefaultTimeout || c.CheckRedirect == nil {
		t.Errorf("Client(0): timeout %v, redirect check set %v", c.Timeout, c.CheckRedirect != nil)
	}
}

func TestControl(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		policy  Policy
		network string
		address string
		blocked bool
	}{
		{"public v4", Policy{}, "tcp4", "93.184.215.14:443", false},
		{"public v6", Policy{}, "tcp6", "[2606:4700::1111]:443", false},
		{"loopback", Policy{}, "tcp", "127.0.0.1:443", true},
		{"zone", Policy{}, "tcp6", "[fe80::1%eth0]:443", true},
		{"loopback allowed", Policy{AllowPrivate: true}, "tcp4", "127.0.0.1:80", false},
		{"udp", Policy{AllowPrivate: true}, "udp", "93.184.215.14:53", true},
		{"unparsable", Policy{AllowPrivate: true}, "tcp", "localhost:80", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.policy.control(tc.network, tc.address, nil)
			if (err != nil) != tc.blocked {
				t.Fatalf("control(%s, %s) = %v, want blocked %v", tc.network, tc.address, err, tc.blocked)
			}
			if err != nil && !errors.Is(err, ErrBlockedAddress) {
				t.Fatalf("control error %v does not wrap ErrBlockedAddress", err)
			}
		})
	}
}
