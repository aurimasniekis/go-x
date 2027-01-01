package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func prefixes(s ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

func TestFindInterface(t *testing.T) {
	t.Parallel()
	all := []netInterface{
		{1, "lo", prefixes("127.0.0.1/8", "::1/128")},
		{2, "eth0", prefixes("10.88.0.2/24", "fe80::2/64")},
		{3, "eth1", prefixes("10.99.0.2/24", "fe80::2/64")},
		{4, "dup", prefixes("10.99.0.2/16")},
	}
	tests := []struct {
		listen, device, network, err string
	}{
		{listen: "127.0.0.1", device: "lo", network: "127.0.0.0/8"},
		{listen: "10.88.0.2", device: "eth0", network: "10.88.0.0/24"},
		{listen: "fe80::2%eth1", device: "eth1", network: "fe80::/64"},
		{listen: "10.88.0.3", err: "no interface holds"},
		{listen: "fe80::2%lo", err: "no interface holds"},
		{listen: "fe80::2%gone", err: "no interface holds"},
		{listen: "fe80::2", err: "several interfaces"},
		{listen: "10.99.0.2", err: "several interfaces"},
	}
	for _, tt := range tests {
		listen := netip.MustParseAddr(tt.listen)
		device, network, err := findInterface(all, listen)
		switch {
		case tt.err != "":
			if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("%s: %q, %v", tt.listen, device, err)
			}
		case err != nil || device != tt.device || network.String() != tt.network:
			t.Errorf("%s: %q, %s, %v", tt.listen, device, network, err)
		}
	}
}

func TestPrefixOf(t *testing.T) {
	t.Parallel()
	mapped := &net.IPNet{IP: net.IPv4(10, 0, 0, 2), Mask: net.CIDRMask(120, 128)}
	for want, a := range map[string]net.Addr{
		"10.0.0.2/24": mapped,
		"fd00::2/64":  &net.IPNet{IP: net.ParseIP("fd00::2"), Mask: net.CIDRMask(64, 128)},
	} {
		if p, ok := prefixOf(a); !ok || p.String() != want {
			t.Errorf("%v: %s, %t", a, p, ok)
		}
	}
	for _, a := range []net.Addr{&net.UnixAddr{}, &net.IPNet{}} {
		if p, ok := prefixOf(a); ok {
			t.Errorf("%v: %s", a, p)
		}
	}
}

func TestFrom(t *testing.T) {
	t.Parallel()
	allowed := prefixes("10.88.0.0/24", "fe80::/64")
	for address, want := range map[string]bool{
		"10.88.0.9:1":          true,
		"[::ffff:10.88.0.9]:1": true,
		"[fe80::9%eth0]:1":     true,
		"10.99.0.9:1":          false,
		"[fd00::1]:1":          false,
	} {
		a := net.TCPAddrFromAddrPort(netip.MustParseAddrPort(address))
		if got := from(allowed, a); got != want {
			t.Errorf("%s: %t", address, got)
		}
	}
	if from(allowed, nil) || from(allowed, &net.UnixAddr{Name: "x"}) {
		t.Error("an address that is not IP was let in")
	}
}

// Without a way to bind, the caller has to bring every socket that is used.
func TestConfine(t *testing.T) {
	t.Parallel()
	all := []netInterface{{1, "lo", prefixes("127.0.0.1/8")}}
	never := errors.New("not called")
	stream := func(context.Context, string, string) (net.Listener, error) { return nil, never }
	packet := func(context.Context, string, string) (net.PacketConn, error) { return nil, never }
	tests := []struct {
		name      string
		c         ClientConfig
		supported bool
		ok        bool
	}{
		{"bound", ClientConfig{DNS: true}, true, true},
		{"no binding, no hooks", ClientConfig{}, false, false},
		{"no binding, TCP hook only", ClientConfig{ListenStream: stream, DNS: true}, false, false},
		{"no binding, UDP hook only", ClientConfig{ListenPacket: packet, DNS: true}, false, false},
		{"no binding, both hooks", ClientConfig{ListenStream: stream, ListenPacket: packet, DNS: true}, false, true},
		{"no binding, no DNS", ClientConfig{ListenStream: stream}, false, true},
	}
	for _, tt := range tests {
		c := tt.c
		c.Listen = netip.MustParseAddr("127.0.0.1")
		c.Sources = prefixes("10.5.0.0/16")
		_, allowed, err := c.confine(all, tt.supported)
		if (err == nil) != tt.ok {
			t.Errorf("%s: %v", tt.name, err)
		}
		if err != nil && !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%s: %v", tt.name, err)
		}
		if err == nil && !slices.Equal(allowed, prefixes("127.0.0.0/8", "10.5.0.0/16")) {
			t.Errorf("%s: allowed %v", tt.name, allowed)
		}
	}
	c := ClientConfig{Listen: netip.MustParseAddr("10.0.0.1")}
	if _, _, err := c.confine(all, true); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("an address of no interface: %v", err)
	}
}

func TestDefaultsAreACopy(t *testing.T) {
	t.Parallel()
	mine := &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12} //nolint:gosec // G402: to see it left alone
	c := ClientConfig{
		Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{443, 80}, Gateway: "gateway.test:443", TLS: mine,
		Token: func(context.Context) (string, error) { return "t", nil },
	}
	got, err := c.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if mine.MinVersion != tls.VersionTLS12 || mine.MaxVersion != tls.VersionTLS12 || mine.ServerName != "" || c.Ports[0] != 443 {
		t.Error("the caller's configuration changed")
	}
	if got.TLS.MinVersion != tls.VersionTLS13 || got.TLS.MaxVersion != 0 || got.TLS.ServerName != "gateway.test" {
		t.Error("the copy is not complete")
	}
}

func TestAnswerOfAnotherStream(t *testing.T) {
	t.Parallel()
	m := &mux{pending: map[uint16]query{}}
	s := &dnsStream{}
	id, _ := m.register(datagram{msg: []byte(testQuery)}, s)
	if _, ok, _ := m.answered(&dnsStream{}, id); ok {
		t.Error("taken from another stream")
	}
	if _, ok, _ := m.answered(s, id); !ok {
		t.Error("not taken from its own")
	}
}

func TestSummary(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		s := newSummary(slog.New(slog.NewTextHandler(&out, nil)))
		lines := func(want ...string) {
			t.Helper()
			synctest.Wait()
			s.mu.Lock()
			got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			out.Reset()
			s.mu.Unlock()
			if got[0] == "" {
				got = nil
			}
			if len(got) != len(want) {
				t.Fatalf("lines %q, want %d", got, len(want))
			}
			for i, w := range want {
				if !strings.Contains(got[i], w) {
					t.Errorf("line %q lacks %q", got[i], w)
				}
			}
		}
		for i := range 100 {
			s.warn("full", "n", i)
		}
		lines("msg=full count=1 n=0")
		s.warn("other")
		lines("msg=other count=1")
		time.Sleep(time.Minute)
		lines("msg=full count=99 n=99")
		s.warn("full", "n", 100)
		lines()
		time.Sleep(time.Minute)
		lines("msg=full count=1 n=100")
		// A quiet minute ends the period.
		time.Sleep(2 * time.Minute)
		s.warn("full", "n", 101)
		s.warn("full", "n", 102)
		lines("count=1 n=101")
		s.close()
		lines("count=1 n=102")
		time.Sleep(time.Hour)
		lines()
	})
}
