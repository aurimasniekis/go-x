package dns_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/aurimasniekis/go-x/network/dns"
)

const (
	typeA     = uint16(dnsmessage.TypeA)
	typeAAAA  = uint16(dnsmessage.TypeAAAA)
	typeTXT   = uint16(dnsmessage.TypeTXT)
	typeMX    = uint16(dnsmessage.TypeMX)
	typeSVCB  = uint16(64)
	typeHTTPS = uint16(65)
)

// server is a Server listening on loopback, UDP and TCP on the same port.
type server struct {
	addr   string
	events chan dns.Event
}

func start(tb testing.TB, h dns.Handler, opts ...dns.Option) server {
	tb.Helper()

	events := make(chan dns.Event, 1000)
	opts = append([]dns.Option{dns.WithObserver(func(e dns.Event) { events <- e })}, opts...)

	s, err := dns.NewServer(h, opts...)
	if err != nil {
		tb.Fatal(err)
	}

	l, pc := listen(tb)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 2)

	go func() { done <- s.ServePacket(ctx, pc) }()
	go func() { done <- s.Serve(ctx, l) }()

	tb.Cleanup(func() {
		cancel()

		for range 2 {
			if err := <-done; !errors.Is(err, context.Canceled) {
				tb.Errorf("serve returned %v, want context.Canceled", err)
			}
		}
	})

	return server{addr: l.Addr().String(), events: events}
}

// listen returns a TCP listener and a UDP socket on one loopback port.
func listen(tb testing.TB) (net.Listener, net.PacketConn) {
	tb.Helper()

	var lc net.ListenConfig

	for range 20 {
		l, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:0")
		if err != nil {
			tb.Fatal(err)
		}

		pc, err := lc.ListenPacket(context.Background(), "udp4", l.Addr().String())
		if err == nil {
			return l, pc
		}

		_ = l.Close()
	}

	tb.Fatal("no port free for both TCP and UDP")

	return nil, nil
}

func (s server) dial(tb testing.TB, network string) net.Conn {
	tb.Helper()

	var d net.Dialer

	c, err := d.DialContext(tb.Context(), network, s.addr)
	if err != nil {
		tb.Fatal(err)
	}

	tb.Cleanup(func() { _ = c.Close() })

	return c
}

// query is a question as a test wants it on the wire.
type query struct {
	id    uint16
	name  string
	qtype uint16
	class dnsmessage.Class
	// udpSize adds an OPT record announcing it.
	udpSize     int
	ednsVersion byte
}

func (q query) pack(tb testing.TB) []byte {
	tb.Helper()

	name, err := dnsmessage.NewName(q.name + ".")
	if err != nil {
		tb.Fatal(err)
	}

	if q.class == 0 {
		q.class = dnsmessage.ClassINET
	}

	if q.qtype == 0 {
		q.qtype = typeA
	}

	m := dnsmessage.Message{
		ID:               q.id,
		RecursionDesired: true,
		Questions:        []dnsmessage.Question{{Name: name, Type: dnsmessage.Type(q.qtype), Class: q.class}},
	}

	if q.udpSize != 0 {
		var h dnsmessage.ResourceHeader
		if err := h.SetEDNS0(q.udpSize, 0, false); err != nil {
			tb.Fatal(err)
		}

		h.TTL |= uint32(q.ednsVersion) << 16
		m.Additionals = []dnsmessage.Resource{{Header: h, Body: &dnsmessage.OPTResource{}}}
	}

	b, err := m.Pack()
	if err != nil {
		tb.Fatal(err)
	}

	return b
}

func send(tb testing.TB, c net.Conn, msg []byte) {
	tb.Helper()

	if _, ok := c.(*net.TCPConn); ok {
		msg = append(binary.BigEndian.AppendUint16(nil, uint16(len(msg))), msg...)
	}

	if _, err := c.Write(msg); err != nil {
		tb.Fatal(err)
	}
}

// read returns the next response as received.
func read(tb testing.TB, c net.Conn) []byte {
	tb.Helper()

	if _, ok := c.(*net.UDPConn); ok {
		buf := make([]byte, 65535)

		n, err := c.Read(buf)
		if err != nil {
			tb.Fatal(err)
		}

		return buf[:n]
	}

	var length [2]byte
	if _, err := io.ReadFull(c, length[:]); err != nil {
		tb.Fatal(err)
	}

	buf := make([]byte, binary.BigEndian.Uint16(length[:]))
	if _, err := io.ReadFull(c, buf); err != nil {
		tb.Fatal(err)
	}

	return buf
}

func unpack(tb testing.TB, b []byte) dnsmessage.Message {
	tb.Helper()

	var m dnsmessage.Message
	if err := m.Unpack(b); err != nil {
		tb.Fatal(err)
	}

	return m
}

// ask sends q and returns the response to it.
func ask(tb testing.TB, c net.Conn, q query) dnsmessage.Message {
	tb.Helper()

	send(tb, c, q.pack(tb))
	m := unpack(tb, read(tb, c))

	if m.ID != q.id || !m.Response {
		tb.Fatalf("response %+v to query %d", m.Header, q.id)
	}

	return m
}

// rcode returns the response code, with the extended bits of the OPT record.
func rcode(m dnsmessage.Message) dnsmessage.RCode {
	for i := range m.Additionals {
		if h := &m.Additionals[i].Header; h.Type == dnsmessage.TypeOPT {
			return h.ExtendedRCode(m.RCode)
		}
	}

	return m.RCode
}

func addresses(m dnsmessage.Message) []netip.Addr {
	var out []netip.Addr

	for i := range m.Answers {
		switch body := m.Answers[i].Body.(type) {
		case *dnsmessage.AResource:
			out = append(out, netip.AddrFrom4(body.A))
		case *dnsmessage.AAAAResource:
			out = append(out, netip.AddrFrom16(body.AAAA))
		}
	}

	return out
}

// answering is a Handler that always says the same.
func answering(a dns.Answer, err error) dns.Handler {
	return dns.HandlerFunc(func(context.Context, dns.Query) (dns.Answer, error) { return a, err })
}

func ips(s ...string) []netip.Addr {
	out := make([]netip.Addr, len(s))
	for i := range s {
		out[i] = netip.MustParseAddr(s[i])
	}

	return out
}

// many returns n distinct IPv4 addresses.
func many(n int) []netip.Addr {
	out := make([]netip.Addr, n)
	for i := range out {
		out[i] = netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)})
	}

	return out
}
