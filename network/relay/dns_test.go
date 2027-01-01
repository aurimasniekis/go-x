package relay_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

func dialUDP(tb testing.TB, address string) net.Conn {
	tb.Helper()
	c, err := (&net.Dialer{}).DialContext(context.Background(), "udp", address)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = c.Close() })
	return c
}

func send(tb testing.TB, c net.Conn, b []byte) {
	tb.Helper()
	if _, err := c.Write(b); err != nil {
		tb.Fatal(err)
	}
}

// receive waits for one datagram. The deadline only stops a broken test.
func receive(tb testing.TB, c net.Conn) []byte {
	tb.Helper()
	if err := c.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		tb.Fatal(err)
	}
	b := make([]byte, 65536)
	n, err := c.Read(b)
	if err != nil {
		tb.Fatal(err)
	}
	return b[:n]
}

// tryExchange sends a query and returns the answer, or nil if none came soon.
func tryExchange(c net.Conn, q []byte) []byte {
	_, _ = c.Write(q)
	_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	b := make([]byte, 65536)
	n, err := c.Read(b)
	if err != nil {
		return nil
	}
	return b[:n]
}

// answerDNS answers every query on c with the query itself, marked as a
// response and followed by pad bytes.
func answerDNS(c net.Conn, pad int) {
	for {
		q, err := readMessage(c)
		if err != nil {
			return
		}
		q[2] |= 0x80
		if writeMessage(c, append(q, make([]byte, pad)...)) != nil {
			return
		}
	}
}

func dnsSetup(t *testing.T) (*relay.Listener, *workloadRelay) {
	t.Helper()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	return gw.l, startRelay(t, relay.ClientConfig{DNS: true, Gateway: gw.addr, TLS: client})
}

func TestDNSOverUDPUsesOneStream(t *testing.T) {
	t.Parallel()
	l, r := dnsSetup(t)
	a, b := dialUDP(t, r.udp), dialUDP(t, r.udp)
	// Two clients with the same identifier.
	send(t, a, dnsQuery(7, 0))
	c := accept(t, l.Service(relay.DNS))
	if c.Service() != relay.DNS || c.LocalAddr().String() != "127.0.0.1:53" {
		t.Errorf("Service, LocalAddr = %v, %v", c.Service(), c.LocalAddr())
	}
	first, err := readMessage(c)
	if err != nil {
		t.Fatal(err)
	}
	send(t, b, dnsQuery(7, 0))
	second, err := readMessage(c)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first[:2], second[:2]) {
		t.Fatal("both queries carry the same identifier on the stream")
	}
	if !bytes.Equal(first[2:], dnsQuery(7, 0)[2:]) {
		t.Errorf("query changed: %x", first)
	}
	// Answered in the other order, each with a mark of its own.
	for i, q := range [][]byte{second, first} {
		q[2] |= 0x80
		if err := writeMessage(c, append(q, byte(i))); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]struct {
		c    net.Conn
		mark byte
	}{"b": {b, 0}, "a": {a, 1}} {
		got := receive(t, want.c)
		if binary.BigEndian.Uint16(got) != 7 || got[len(got)-1] != want.mark {
			t.Errorf("client %s got %x", name, got)
		}
	}
	if n := len(r.dials()); n != 1 {
		t.Errorf("%d streams, want 1", n)
	}
}

func TestDNSOverUDPTruncates(t *testing.T) {
	t.Parallel()
	query := dnsQuery(1, 0)
	tests := []struct {
		name      string
		announced uint16
		pad       int
		truncated bool
	}{
		{"fits 512", 0, 512 - len(query), false},
		{"over 512", 0, 513 - len(query), true},
		{"within the announced size", 1000, 900, false},
		{"over the announced size", 800, 900, true},
		{"never over 1232", 4096, 1300, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, r := dnsSetup(t)
			u := dialUDP(t, r.udp)
			send(t, u, dnsQuery(1, tt.announced))
			go answerDNS(accept(t, l.Service(relay.DNS)), tt.pad)
			got := receive(t, u)
			if tc := got[2]&0x02 != 0; tc != tt.truncated {
				t.Fatalf("truncated = %t, %d bytes", tc, len(got))
			}
			if tt.truncated && !bytes.Equal(got[12:], query[12:]) {
				t.Errorf("a truncated answer holds %x", got[12:])
			}
		})
	}
}

func TestDNSOverUDPIgnoresWhatIsNoQuery(t *testing.T) {
	t.Parallel()
	l, r := dnsSetup(t)
	u := dialUDP(t, r.udp)
	response := dnsQuery(1, 0)
	response[2] |= 0x80
	send(t, u, []byte("short"))
	send(t, u, response)
	send(t, u, make([]byte, 5000))
	send(t, u, dnsQuery(2, 0))
	q, err := readMessage(accept(t, l.Service(relay.DNS)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(q[2:], dnsQuery(2, 0)[2:]) {
		t.Errorf("the first query on the stream is %x", q)
	}
}

func TestDNSOverTCP(t *testing.T) {
	t.Parallel()
	l, r := dnsSetup(t)
	w := dial(t, r.tcp[53])
	if err := writeMessage(w, dnsQuery(9, 0)); err != nil {
		t.Fatal(err)
	}
	c := accept(t, l.Service(relay.DNS))
	if got, want := c.LocalAddr().String(), w.RemoteAddr().String(); got != want {
		t.Errorf("LocalAddr = %s, want %s", got, want)
	}
	go answerDNS(c, 2000)
	got, err := readMessage(w)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if len(got) != len(dnsQuery(9, 0))+2000 {
		t.Errorf("answer of %d bytes: TCP is not truncated", len(got))
	}
}
