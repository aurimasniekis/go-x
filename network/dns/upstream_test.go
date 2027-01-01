package dns_test

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// upstream is a fake resolver on a loopback port, over UDP and TCP.
type upstream struct {
	addr netip.AddrPort
	pc   net.PacketConn

	mu    sync.Mutex
	asked []string // "udp a.example.test. A"
}

// replies is what an upstream sends for one query, in order.
type replies func(q dnsmessage.Message, tcp bool) [][]byte

func startUpstream(tb testing.TB, handle replies) *upstream {
	tb.Helper()

	l, pc := listen(tb)
	u := &upstream{addr: netip.MustParseAddrPort(l.Addr().String()), pc: pc}

	var wg sync.WaitGroup

	wg.Go(func() {
		buf := make([]byte, 65535)

		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}

			msg := slices.Clone(buf[:n])

			wg.Go(func() {
				for _, r := range u.handle(msg, false, handle) {
					_, _ = pc.WriteTo(r, from)
				}
			})
		}
	})

	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			wg.Go(func() {
				defer func() { _ = c.Close() }()

				var length [2]byte
				if _, err := io.ReadFull(c, length[:]); err != nil {
					return
				}

				msg := make([]byte, binary.BigEndian.Uint16(length[:]))
				if _, err := io.ReadFull(c, msg); err != nil {
					return
				}

				for _, r := range u.handle(msg, true, handle) {
					frame := binary.BigEndian.AppendUint16(nil, uint16(len(r)))
					_, _ = c.Write(append(frame, r...))
				}
			})
		}
	})

	tb.Cleanup(func() {
		_ = l.Close()
		_ = pc.Close()

		wg.Wait()
	})

	return u
}

func (u *upstream) handle(msg []byte, tcp bool, handle replies) [][]byte {
	var q dnsmessage.Message
	if err := q.Unpack(msg); err != nil || len(q.Questions) != 1 {
		return nil
	}

	network := "udp"
	if tcp {
		network = "tcp"
	}

	u.mu.Lock()
	u.asked = append(u.asked, network+" "+q.Questions[0].Name.String()+" "+
		strings.TrimPrefix(q.Questions[0].Type.String(), "Type"))
	u.mu.Unlock()

	return handle(q, tcp)
}

// queries returns what was asked, sorted.
func (u *upstream) queries() []string {
	u.mu.Lock()
	defer u.mu.Unlock()

	return slices.Sorted(slices.Values(u.asked))
}

func (u *upstream) count() int { return len(u.queries()) }

// response is a response to q from a recursive resolver.
func response(q dnsmessage.Message) dnsmessage.Message {
	return dnsmessage.Message{
		ID: q.ID, Response: true, RecursionDesired: true, RecursionAvailable: true,
		Questions: slices.Clone(q.Questions),
	}
}

func pack(m dnsmessage.Message) []byte {
	b, err := m.Pack()
	if err != nil {
		panic(err)
	}

	return b
}

func record(name string, ttl uint32, body dnsmessage.ResourceBody) dnsmessage.Resource {
	var t dnsmessage.Type

	switch body.(type) {
	case *dnsmessage.AResource:
		t = dnsmessage.TypeA
	case *dnsmessage.AAAAResource:
		t = dnsmessage.TypeAAAA
	case *dnsmessage.CNAMEResource:
		t = dnsmessage.TypeCNAME
	case *dnsmessage.SOAResource:
		t = dnsmessage.TypeSOA
	case *dnsmessage.NSResource:
		t = dnsmessage.TypeNS
	}

	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{
			Name: dnsmessage.MustNewName(name), Type: t, Class: dnsmessage.ClassINET, TTL: ttl,
		},
		Body: body,
	}
}

func a(name string, ttl uint32, addr string) dnsmessage.Resource {
	ip := netip.MustParseAddr(addr)
	if ip.Is4() {
		return record(name, ttl, &dnsmessage.AResource{A: ip.As4()})
	}

	return record(name, ttl, &dnsmessage.AAAAResource{AAAA: ip.As16()})
}

func cname(name string, ttl uint32, target string) dnsmessage.Resource {
	return record(name, ttl, &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName(target)})
}

func soa(zone string, ttl, minimum uint32) dnsmessage.Resource {
	return record(zone, ttl, &dnsmessage.SOAResource{
		NS: dnsmessage.MustNewName("ns.test."), MBox: dnsmessage.MustNewName("admin.test."), MinTTL: minimum,
	})
}

// addressesOf answers A questions with v4 and AAAA questions with v6, whichever
// are among addrs.
func addressesOf(ttl uint32, addrs ...string) replies {
	return func(q dnsmessage.Message, _ bool) [][]byte {
		m := response(q)
		name := q.Questions[0].Name.String()

		for _, s := range addrs {
			if netip.MustParseAddr(s).Is4() == (q.Questions[0].Type == dnsmessage.TypeA) {
				m.Answers = append(m.Answers, a(name, ttl, s))
			}
		}

		return [][]byte{pack(m)}
	}
}

// failing answers every query with rcode.
func failing(rcode dnsmessage.RCode) replies {
	return func(q dnsmessage.Message, _ bool) [][]byte {
		m := response(q)
		m.RCode = rcode

		return [][]byte{pack(m)}
	}
}

// silent never answers.
func silent(dnsmessage.Message, bool) [][]byte { return nil }

// held answers like next after release is closed.
func held(release <-chan struct{}, next replies) replies {
	return func(q dnsmessage.Message, tcp bool) [][]byte {
		<-release

		return next(q, tcp)
	}
}

// closedPort returns a loopback address nothing listens on.
func closedPort(tb testing.TB) netip.AddrPort {
	tb.Helper()

	var lc net.ListenConfig

	pc, err := lc.ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}

	addr := netip.MustParseAddrPort(pc.LocalAddr().String())
	_ = pc.Close()

	return addr
}
