package relay

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"
)

func TestFrame(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("t", MaxTokenLength)
	tests := []struct {
		name string
		in   frame
		want netip.AddrPort
	}{
		{"IPv4", frame{TCP, netip.MustParseAddrPort("10.0.0.2:443"), "t"}, netip.MustParseAddrPort("10.0.0.2:443")},
		{"IPv6, longest token", frame{DNS, netip.MustParseAddrPort("[fd00::2]:53"), long}, netip.MustParseAddrPort("[fd00::2]:53")},
		{"mapped", frame{TCP, netip.MustParseAddrPort("[::ffff:10.0.0.2]:80"), "t"}, netip.MustParseAddrPort("10.0.0.2:80")},
		{"zone", frame{TCP, netip.MustParseAddrPort("[fe80::1%eth0]:80"), "t"}, netip.MustParseAddrPort("[fe80::1]:80")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, err := appendFrame(nil, tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > maxFrame {
				t.Errorf("%d bytes", len(b))
			}
			r := bytes.NewReader(append(b, "payload"...))
			got, err := readFrame(r)
			if err != nil {
				t.Fatal(err)
			}
			if got.service != tt.in.service || got.local != tt.want || got.token != tt.in.token {
				t.Errorf("got %v %v, token of %d bytes", got.service, got.local, len(got.token))
			}
			if r.Len() != len("payload") {
				t.Errorf("%d bytes left, want the payload", r.Len())
			}
		})
	}
}

func TestFrameRefusesToEncode(t *testing.T) {
	t.Parallel()
	local := netip.MustParseAddrPort("10.0.0.2:443")
	for name, f := range map[string]frame{
		"no address": {TCP, netip.AddrPort{}, "t"},
		"no port":    {TCP, netip.AddrPortFrom(local.Addr(), 0), "t"},
		"no token":   {TCP, local, ""},
		"long token": {TCP, local, strings.Repeat("s", MaxTokenLength+1)},
	} {
		if _, err := appendFrame(nil, f); !errors.Is(err, errFrame) || strings.Contains(err.Error(), "sss") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

var badFrames = map[string]string{ //nolint:gosec // G101: frames, not credentials
	"short length":    "\x00\x04\x01\x01\x04\x00",
	"long length":     "\x0f\xff",
	"version":         "\x00\x0a\x02\x01\x04\x7f\x00\x00\x01\x00\x50t",
	"address length":  "\x00\x0a\x01\x01\x05\x7f\x00\x00\x01\x00\x50t",
	"address too big": "\x00\x0a\x01\x01\x10\x7f\x00\x00\x01\x00\x50t",
	"no token":        "\x00\x09\x01\x01\x04\x7f\x00\x00\x01\x00\x50",
	"port 0":          "\x00\x0a\x01\x01\x04\x7f\x00\x00\x01\x00\x00t",
}

func TestReadFrameRefuses(t *testing.T) {
	t.Parallel()
	for name, in := range badFrames {
		if _, err := readFrame(strings.NewReader(in)); !errors.Is(err, errFrame) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, in := range []string{"", "\x00", "\x00\x0a\x01"} {
		if _, err := readFrame(strings.NewReader(in)); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func FuzzReadFrame(f *testing.F) {
	good, err := appendFrame(nil, frame{TCP, netip.MustParseAddrPort("10.0.0.2:443"), "token"})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	for _, in := range badFrames {
		f.Add([]byte(in))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		r := bytes.NewReader(in)
		got, err := readFrame(r)
		if read := len(in) - r.Len(); read > maxFrame {
			t.Fatalf("read %d bytes", read)
		}
		if err != nil {
			return
		}
		// What is read can be sent again, and means the same.
		b, err := appendFrame(nil, got)
		if err != nil {
			t.Fatal(err)
		}
		again, err := readFrame(bytes.NewReader(b))
		if err != nil || again != got {
			t.Fatalf("%v: %v %v", err, again.local, got.local)
		}
	})
}

// query is "a.test" A IN with an OPT record announcing 1000 bytes.
const testQuery = "\x00\x01\x01\x00\x00\x01\x00\x00\x00\x00\x00\x01\x01a\x04test\x00\x00\x01\x00\x01" +
	"\x00\x00\x29\x03\xe8\x00\x00\x00\x00\x00\x00"

func TestDNSMessage(t *testing.T) {
	t.Parallel()
	q := []byte(testQuery)
	if got := udpLimit(q); got != 1000 {
		t.Errorf("udpLimit = %d", got)
	}
	// A record before the OPT record is skipped.
	with := append([]byte(nil), q[:24]...)
	with[11] = 2
	with = append(with, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4, 1, 2, 3, 4)
	with = append(with, q[24:]...)
	if got := udpLimit(with); got != 1000 {
		t.Errorf("udpLimit after a record = %d", got)
	}
	for name, in := range map[string]string{
		"no question":    testQuery[:4] + "\x00\x00" + testQuery[6:],
		"cut name":       testQuery[:14],
		"cut question":   testQuery[:22],
		"reserved label": testQuery[:12] + "\x80",
		"cut record":     testQuery[:28],
		"cut pointer":    testQuery[:12] + "\xc0",
	} {
		if got := udpLimit([]byte(in)); got != minUDPAnswer {
			t.Errorf("%s: udpLimit = %d", name, got)
		}
	}
	// A name longer than DNS allows is no question, so that SERVFAIL cannot be
	// larger than a UDP answer may be.
	long := append([]byte(nil), q[:dnsHeader]...)
	for range 60 {
		long = append(long, 63)
		long = append(long, make([]byte, 63)...)
	}
	long = append(long, 0, 0, 1, 0, 1)
	if got := serverFailure(long); len(got) != dnsHeader {
		t.Errorf("SERVFAIL of %d bytes for a name of %d", len(got), len(long)-dnsHeader-4)
	}
	fail := serverFailure(q)
	if len(fail) != 24 || fail[2] != 0x81 || fail[3] != 0x82 || binary.BigEndian.Uint16(fail[10:]) != 0 {
		t.Errorf("serverFailure = %x", fail)
	}
	if got := truncated(q[:14]); len(got) != dnsHeader || got[5] != 0 || got[2]&flagTruncated == 0 {
		t.Errorf("truncated without a question = %x", got)
	}
}

func FuzzDNSMessage(f *testing.F) {
	f.Add([]byte(testQuery))
	f.Fuzz(func(t *testing.T, in []byte) {
		if n := udpLimit(in); n < minUDPAnswer || n > maxUDPAnswer {
			t.Fatalf("udpLimit = %d", n)
		}
		if len(in) < dnsHeader {
			return
		}
		for _, out := range [][]byte{truncated(in), serverFailure(in)} {
			if len(out) < dnsHeader || len(out) > len(in) {
				t.Fatalf("%d bytes from %d", len(out), len(in))
			}
		}
	})
}

func TestMuxBoundsQueriesInFlight(t *testing.T) {
	t.Parallel()
	m := &mux{pending: map[uint16]query{}, next: 65535}
	s := &dnsStream{}
	d := datagram{msg: []byte(testQuery)}
	seen := map[uint16]bool{}
	for range maxInFlight {
		id, err := m.register(d, s)
		if err != nil || seen[id] {
			t.Fatalf("register = %d, %v", id, err)
		}
		seen[id] = true
	}
	if _, err := m.register(d, s); !errors.Is(err, errBusy) {
		t.Errorf("past the bound: %v", err)
	}
	// A used identifier is skipped.
	delete(m.pending, 5)
	m.next = 0
	if id, _ := m.register(d, s); id != 5 {
		t.Errorf("identifier %d, want the free one", id)
	}
}

func BenchmarkFrame(b *testing.B) {
	f := frame{TCP, netip.MustParseAddrPort("10.0.0.2:443"), strings.Repeat("t", 64)}
	buf := make([]byte, 0, maxFrame)
	r := bytes.NewReader(nil)
	b.ReportAllocs()
	for b.Loop() {
		out, err := appendFrame(buf, f)
		if err != nil {
			b.Fatal(err)
		}
		r.Reset(out)
		if _, err := readFrame(r); err != nil {
			b.Fatal(err)
		}
	}
}
