package webhook_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/webhook"
)

// fakeResolver answers every A query with addr, in process over net.Pipe. It
// stands in for a DNS server that points a public-looking name inwards.
func fakeResolver(addr netip.Addr) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go serveDNS(server, addr)
			return client, nil
		},
	}
}

func serveDNS(conn net.Conn, addr netip.Addr) {
	defer func() { _ = conn.Close() }()
	for {
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		query := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, query); err != nil || len(query) < 12 {
			return
		}
		end := 12
		for end < len(query) && query[end] != 0 {
			end += int(query[end]) + 1
		}
		end += 5 // zero label, QTYPE, QCLASS
		if end > len(query) {
			return
		}
		resp := append([]byte(nil), query[:2]...)
		resp = append(resp, 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0)
		resp = append(resp, query[12:end]...)
		if binary.BigEndian.Uint16(query[end-4:]) == 1 { // A
			resp[7] = 1
			resp = append(resp, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
			ip := addr.As4()
			resp = append(resp, ip[:]...)
		}
		out := binary.BigEndian.AppendUint16(nil, uint16(len(resp)))
		if _, err := conn.Write(append(out, resp...)); err != nil {
			return
		}
	}
}

func TestPrivateAddressAfterSavingIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	port := r.URL[strings.LastIndex(r.URL, ":"):]
	f.hooks = f.open(t, netpolicy.Policy{AllowHTTP: func(string) bool { return true }})
	f.endpoint(t, "http://hooks.example.test"+port) // saved: the name is not resolved
	f.hooks.UseResolver(fakeResolver(netip.MustParseAddr("127.0.0.1")))
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	d := f.delivery(t)
	if d.State != webhook.StatePending || d.LastError != "address not allowed" || d.LastStatus != 0 {
		t.Fatalf("delivery = %+v", d)
	}
	if len(r.got) != 0 {
		t.Fatal("the private receiver was reached")
	}
}

// The client that New makes refuses the address by itself, without the check of
// the URL before a send.
func TestClientRefusesPrivateAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	client := f.open(t, netpolicy.Policy{}).Client()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, netpolicy.ErrBlockedAddress) || len(r.got) != 0 {
		t.Fatalf("Do = %v", err)
	}
}

// Go never sends loopback addresses to a proxy, so the receiver has a name.
func TestProxyEnvironmentIsIgnored(t *testing.T) {
	proxy := newReceiver(t)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	f := newFixture(t)
	r := newReceiver(t)
	f.hooks.UseResolver(fakeResolver(netip.MustParseAddr("127.0.0.1")))
	f.endpoint(t, "http://hooks.example.test"+r.URL[strings.LastIndex(r.URL, ":"):])
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	if len(proxy.got) != 0 || len(r.got) != 1 {
		t.Errorf("proxy got %d, receiver %d", len(proxy.got), len(r.got))
	}
}

func TestPolicyCheckedBeforeSend(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	// The policy is stricter than when the endpoint was saved.
	f.hooks = f.open(t, netpolicy.Policy{})
	f.drain(t, 1)
	if d := f.delivery(t); d.LastError != "url not allowed" || len(r.got) != 0 {
		t.Fatalf("delivery = %+v", d)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	target := newReceiver(t)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	f.endpoint(t, redirect.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	if d := f.delivery(t); d.LastStatus != 307 || d.State != webhook.StatePending || len(target.got) != 0 {
		t.Fatalf("delivery = %+v, target got %d", d, len(target.got))
	}
}
