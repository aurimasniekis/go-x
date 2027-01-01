package dns

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func fuzzServer(tb testing.TB) *Server {
	tb.Helper()

	s, err := NewServer(Arrival(nil), WithRateLimit(1e12, 1<<30))
	if err != nil {
		tb.Fatal(err)
	}

	return s
}

func seeds() [][]byte {
	var out [][]byte

	for _, name := range []string{"api.example.test.", "localhost."} {
		m := dnsmessage.Message{
			ID: 1,
			Questions: []dnsmessage.Question{{
				Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET,
			}},
		}

		b, err := m.Pack()
		if err != nil {
			panic(err)
		}

		out = append(out, b)
		// The same with an OPT record.
		opt := append(bytes.Clone(b), 0, 0, 41, 4, 208, 0, 0, 0, 0, 0, 0)
		opt[11] = 1
		out = append(out, opt)
	}

	return out
}

// checkResponse verifies what must hold for every response.
func checkResponse(t *testing.T, query, response []byte, limit int) {
	t.Helper()

	var m dnsmessage.Message
	if err := m.Unpack(response); err != nil {
		t.Fatalf("response does not parse: %v", err)
	}

	if !m.Response || m.ID != binary.BigEndian.Uint16(query) || len(response) > limit {
		t.Fatalf("response %+v of %d bytes", m.Header, len(response))
	}
}

// FuzzMessage feeds one datagram to the read path.
func FuzzMessage(f *testing.F) {
	for _, s := range seeds() {
		f.Add(s)
	}

	s := fuzzServer(f)

	f.Fuzz(func(t *testing.T, msg []byte) {
		var (
			wg   sync.WaitGroup
			sent [][]byte
		)

		ok := s.dispatch(t.Context(), &wg, s.newLimits(), exchange{
			msg:   msg,
			local: netip.MustParseAddrPort("10.0.0.1:53"),
			send:  func(b []byte) { sent = append(sent, b) },
		})
		wg.Wait()

		if (!ok && len(sent) != 0) || (ok && len(sent) != 1) {
			t.Fatalf("answered %v, sent %d", ok, len(sent))
		}

		for _, b := range sent {
			checkResponse(t, msg, b, maxUDP)
		}
	})
}

// scripted is a connection that reads a fixed stream and collects what is
// written.
type scripted struct {
	net.Conn

	in  *bytes.Reader
	mu  sync.Mutex
	out bytes.Buffer
}

func (c *scripted) Read(b []byte) (int, error) { return c.in.Read(b) }

func (c *scripted) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.out.Write(b)
}

func (c *scripted) Close() error        { return nil }
func (c *scripted) LocalAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 53} }

func (c *scripted) RemoteAddr() net.Addr             { return &net.TCPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 5000} }
func (c *scripted) SetReadDeadline(time.Time) error  { return nil }
func (c *scripted) SetWriteDeadline(time.Time) error { return nil }

// FuzzStream feeds the bytes of one connection to the read path.
func FuzzStream(f *testing.F) {
	for _, s := range seeds() {
		framed := append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...)
		f.Add(framed)
		f.Add(append(bytes.Clone(framed), framed...))
	}

	s := fuzzServer(f)

	f.Fuzz(func(t *testing.T, stream []byte) {
		c := &scripted{in: bytes.NewReader(stream)}
		s.serveConn(context.Background(), c, s.newLimits())

		for out := c.out.Bytes(); len(out) > 0; {
			n := int(binary.BigEndian.Uint16(out))

			var m dnsmessage.Message
			if err := m.Unpack(out[2 : 2+n]); err != nil || !m.Response {
				t.Fatalf("bad response: %v", err)
			}

			out = out[2+n:]
		}
	})
}

func BenchmarkDispatch(b *testing.B) {
	s := fuzzServer(b)
	lim := s.newLimits()
	x := exchange{msg: seeds()[1], local: netip.MustParseAddrPort("10.0.0.1:53"), send: func([]byte) {}}

	var wg sync.WaitGroup

	for b.Loop() {
		s.dispatch(b.Context(), &wg, lim, x)
		wg.Wait()
	}
}
