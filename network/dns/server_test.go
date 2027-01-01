package dns_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/aurimasniekis/go-x/network/dns"
)

func TestBadMessages(t *testing.T) {
	t.Parallel()

	good := query{id: 7, name: "api.example.test"}
	header := func(flags uint16, questions, answers, authorities, additionals uint16, rest ...byte) []byte {
		b := binary.BigEndian.AppendUint16(nil, 7)
		for _, v := range []uint16{flags, questions, answers, authorities, additionals} {
			b = binary.BigEndian.AppendUint16(b, v)
		}

		return append(b, rest...)
	}
	question := []byte("\x03api\x04test\x00\x00\x01\x00\x01")
	opt := []byte("\x00\x00\x29\x04\xd0\x00\x00\x00\x00\x00\x00")

	const dropped = dnsmessage.RCode(0xFFFF)

	tests := []struct {
		name string
		msg  func(t *testing.T) []byte
		want dnsmessage.RCode
	}{
		{"short", func(*testing.T) []byte { return []byte{0, 7, 1, 0} }, dropped},
		{"response", func(*testing.T) []byte { return header(0x8000, 1, 0, 0, 0, question...) }, dropped},
		{"oversized", func(t *testing.T) []byte { t.Helper(); return append(good.pack(t), make([]byte, 1232)...) }, dropped},
		{"no question", func(*testing.T) []byte { return header(0, 0, 0, 0, 0) }, dnsmessage.RCodeFormatError},
		{"two questions", func(*testing.T) []byte {
			return header(0, 2, 0, 0, 0, append(slices.Clone(question), question...)...)
		}, dnsmessage.RCodeFormatError},
		{"with an answer", func(*testing.T) []byte { return header(0, 1, 1, 0, 0, question...) }, dnsmessage.RCodeFormatError},
		{"with an authority", func(*testing.T) []byte { return header(0, 1, 0, 1, 0, question...) }, dnsmessage.RCodeFormatError},
		{"question missing", func(*testing.T) []byte { return header(0, 1, 0, 0, 0) }, dnsmessage.RCodeFormatError},
		{"pointer loop", func(*testing.T) []byte { return header(0, 1, 0, 0, 0, 0xC0, 0x0C, 0, 1, 0, 1) }, dnsmessage.RCodeFormatError},
		{"dot in a label", func(*testing.T) []byte {
			return header(0, 1, 0, 0, 0, []byte("\x08api.test\x00\x00\x01\x00\x01")...)
		}, dnsmessage.RCodeFormatError},
		{"additional missing", func(*testing.T) []byte { return header(0, 1, 0, 0, 1, question...) }, dnsmessage.RCodeFormatError},
		{"two OPT records", func(*testing.T) []byte {
			return header(0, 1, 0, 0, 2, slices.Concat(question, opt, opt)...)
		}, dnsmessage.RCodeFormatError},
		{"bytes after the query", func(t *testing.T) []byte { t.Helper(); return append(good.pack(t), 0) }, dnsmessage.RCodeFormatError},
		{"bytes after the OPT record", func(*testing.T) []byte {
			return header(0, 1, 0, 0, 1, slices.Concat(question, opt, []byte{0})...)
		}, dnsmessage.RCodeFormatError},
		{"OPT record with a name", func(*testing.T) []byte {
			return header(0, 1, 0, 0, 1, slices.Concat(question, []byte("\x01a"), opt)...)
		}, dnsmessage.RCodeFormatError},
		{"254 byte name", func(*testing.T) []byte {
			return header(0, 1, 0, 0, 0, longQuestion(62)...)
		}, dnsmessage.RCodeFormatError},
		{"notify", func(*testing.T) []byte { return header(4<<11, 1, 0, 0, 0, question...) }, dnsmessage.RCodeNotImplemented},
		{"chaos class", func(t *testing.T) []byte {
			t.Helper()

			return query{id: 7, name: "api.example.test", class: dnsmessage.ClassCHAOS}.pack(t)
		}, dnsmessage.RCodeRefused},
		{"EDNS version 1", func(t *testing.T) []byte {
			t.Helper()

			return query{id: 7, name: "api.example.test", udpSize: 1232, ednsVersion: 1}.pack(t)
		}, dnsmessage.RCode(16)},
	}

	for _, network := range []string{"udp", "tcp"} {
		for _, tt := range tests {
			t.Run(network+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				var calls atomic.Int32

				s := start(t, dns.HandlerFunc(func(context.Context, dns.Query) (dns.Answer, error) {
					calls.Add(1)

					return dns.Answer{Kind: dns.NoData}, nil
				}))
				c := s.dial(t, network)
				send(t, c, tt.msg(t))

				switch {
				case tt.want != dropped:
					m := unpack(t, read(t, c))
					if m.ID != 7 || !m.Response || rcode(m) != tt.want {
						t.Errorf("got %+v rcode %v, want %v", m.Header, rcode(m), tt.want)
					}
				case network == "udp":
					// The next response belongs to the next query.
					probe := query{id: 8, name: "api.example.test"}
					ask(t, c, probe)
				default:
					if _, err := c.Read(make([]byte, 1)); err == nil {
						t.Error("connection answered, want it closed")
					}
				}

				e := <-s.events
				if e.Outcome != dns.OutcomeInvalid && e.Outcome != dns.OutcomeRefused {
					t.Errorf("outcome %q", e.Outcome)
				}

				// Over UDP a dropped message is followed by the probe.
				probed := tt.want == dropped && network == "udp"
				if got := calls.Load(); !probed && got != 0 {
					t.Errorf("handler called %d times", got)
				}
			})
		}
	}
}

func TestResponseSize(t *testing.T) {
	t.Parallel()

	s := start(t, answering(dns.Answer{Kind: dns.Addresses, Addrs: many(200)}, nil))

	tests := []struct {
		name      string
		udpSize   int
		limit     int
		truncated bool
	}{
		{"without EDNS", 0, 512, true},
		{"announces less than 512", 100, 512, true},
		{"announces 800", 800, 800, true},
		{"announces more than the server sends", 4096, 1232, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := s.dial(t, "udp")
			send(t, c, query{id: 1, name: "big.example.test", udpSize: tt.udpSize}.pack(t))
			b := read(t, c)
			m := unpack(t, b)

			if len(b) > tt.limit || m.Truncated != tt.truncated || len(m.Answers) != 0 {
				t.Errorf("%d bytes, truncated %v, %d answers", len(b), m.Truncated, len(m.Answers))
			}

			if got := len(m.Additionals); (got == 1) != (tt.udpSize != 0) {
				t.Errorf("%d OPT records", got)
			}
		})
	}

	t.Run("fits the announced size", func(t *testing.T) {
		t.Parallel()

		s := start(t, answering(dns.Answer{Kind: dns.Addresses, Addrs: many(40)}, nil))
		c := s.dial(t, "udp")
		send(t, c, query{id: 1, name: "big.example.test", udpSize: 1232}.pack(t))
		b := read(t, c)

		if m := unpack(t, b); len(b) <= 512 || len(b) > 1232 || m.Truncated || len(m.Answers) != 40 {
			t.Errorf("%d bytes, truncated %v, %d answers", len(b), m.Truncated, len(m.Answers))
		}
	})

	t.Run("TCP gets everything", func(t *testing.T) {
		t.Parallel()

		m := ask(t, s.dial(t, "tcp"), query{id: 2, name: "big.example.test"})
		if m.Truncated || len(m.Answers) != 200 {
			t.Errorf("truncated %v, %d answers", m.Truncated, len(m.Answers))
		}
	})
}

func TestAnswerTooLarge(t *testing.T) {
	t.Parallel()

	for name, n := range map[string]int{"over 65535 bytes": 4096, "over the record cap": 4097} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := start(t, answering(dns.Answer{Kind: dns.Addresses, Addrs: many(n)}, nil))

			m := ask(t, s.dial(t, "tcp"), query{id: 1, name: "big.example.test"})
			if e := <-s.events; m.RCode != dnsmessage.RCodeServerFailure || !errors.Is(e.Err, dns.ErrAnswerTooLarge) {
				t.Errorf("rcode %v, event %+v", m.RCode, e)
			}
		})
	}
}

func TestNames(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 63)
	tests := []struct {
		name, ask, want string
		refused         bool
	}{
		{name: "lower case", ask: "api.example.test", want: "api.example.test"},
		{name: "mixed case", ask: "API.Example.TeSt", want: "api.example.test"},
		{name: "underscore, hyphen and digits", ask: "_srv.a-1.test", want: "_srv.a-1.test"},
		{name: "long label", ask: long + ".test", want: long + ".test"},
		{name: "not ASCII", ask: "b\xc3\xbccher.test", refused: true},
		{name: "letter that lowers to ASCII", ask: "\xe2\x84\xaa.test", refused: true},
		{name: "high byte", ask: "a\xff.test", refused: true},
		{name: "space", ask: "a b.test", refused: true},
		{name: "control byte", ask: "a\x00b.test", refused: true},
		{name: "slash", ask: "a/b.test", refused: true},
		{name: "wildcard", ask: "*.example.test", refused: true},
		{name: "single label", ask: "localhost", want: "localhost", refused: true},
		{name: "reverse IPv4", ask: "1.0.0.127.in-addr.arpa", want: "1.0.0.127.in-addr.arpa", refused: true},
		{name: "reverse IPv6", ask: "1.0.IP6.ARPA", want: "1.0.ip6.arpa", refused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32

			s := start(t, dns.HandlerFunc(func(_ context.Context, q dns.Query) (dns.Answer, error) {
				calls.Add(1)

				if q.Name != tt.want {
					t.Errorf("handler got %q", q.Name)
				}

				return dns.Answer{Kind: dns.NoData}, nil
			}))
			m := ask(t, s.dial(t, "udp"), query{id: 1, name: tt.ask})

			// The question is echoed as sent, for clients that vary the case.
			if got := m.Questions[0].Name.String(); got != tt.ask+"." {
				t.Errorf("echoed %q", got)
			}

			wantCode, wantOutcome, wantCalls := dnsmessage.RCodeSuccess, dns.OutcomeNoData, int32(1)
			if tt.refused {
				wantCode, wantOutcome, wantCalls = dnsmessage.RCodeRefused, dns.OutcomeRefused, 0
			}

			e := <-s.events
			if m.RCode != wantCode || e.Outcome != wantOutcome || e.Query.Name != tt.want || calls.Load() != wantCalls {
				t.Errorf("rcode %v, event %+v, %d calls", m.RCode, e, calls.Load())
			}
		})
	}
}

func TestRecordTypes(t *testing.T) {
	t.Parallel()

	s := start(t, dns.HandlerFunc(func(_ context.Context, q dns.Query) (dns.Answer, error) {
		if q.Name == "gone.example.test" {
			return dns.Answer{}, nil
		}

		return dns.Answer{Kind: dns.Addresses, Addrs: ips("10.0.0.1", "fd00::1%eth0", "::ffff:10.0.0.2")}, nil
	}))

	tests := []struct {
		name  string
		qtype uint16
		want  []netip.Addr
	}{
		{"A", typeA, ips("10.0.0.1", "10.0.0.2")},
		{"AAAA", typeAAAA, ips("fd00::1")},
		{"HTTPS", typeHTTPS, nil},
		{"SVCB", typeSVCB, nil},
		{"TXT", typeTXT, nil},
		{"MX", typeMX, nil},
		{"ANY", 255, nil},
		{"unknown", 65280, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := s.dial(t, "udp")

			m := ask(t, c, query{id: 1, name: "api.example.test", qtype: tt.qtype})
			if m.RCode != dnsmessage.RCodeSuccess || !m.Authoritative || !m.RecursionAvailable || !m.RecursionDesired ||
				!slices.Equal(addresses(m), tt.want) || len(m.Answers) != len(tt.want) {
				t.Errorf("got %+v with %v", m.Header, addresses(m))
			}

			m = ask(t, c, query{id: 2, name: "gone.example.test", qtype: tt.qtype})
			if m.RCode != dnsmessage.RCodeNameError {
				t.Errorf("missing name: rcode %v", m.RCode)
			}
		})
	}
}

func TestOnlyOtherFamily(t *testing.T) {
	t.Parallel()

	s := start(t, answering(dns.Answer{Kind: dns.Addresses, Addrs: append(ips("10.0.0.1"), netip.Addr{})}, nil))

	m := ask(t, s.dial(t, "udp"), query{id: 1, name: "api.example.test", qtype: typeAAAA})
	if e := <-s.events; m.RCode != dnsmessage.RCodeSuccess || len(m.Answers) != 0 ||
		e.Outcome != dns.OutcomeNoData || e.Query.Type != typeAAAA {
		t.Errorf("rcode %v, event %+v", m.RCode, e)
	}
}

func TestTTL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ttl  dns.Answer
		want uint32
	}{
		{"default", dns.Answer{}, 5},
		{"rounded up", dns.Answer{TTL: 1}, 1},
		{"minutes", dns.Answer{TTL: 120e9}, 120},
		{"negative", dns.Answer{TTL: -1}, 0},
		{"huge", dns.Answer{TTL: 1<<63 - 1}, 1<<31 - 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := tt.ttl
			a.Kind, a.Addrs = dns.Addresses, ips("10.0.0.1")
			s := start(t, answering(a, nil))

			m := ask(t, s.dial(t, "udp"), query{id: 1, name: "api.example.test"})
			if got := m.Answers[0].Header.TTL; got != tt.want {
				t.Errorf("TTL %d, want %d", got, tt.want)
			}
		})
	}
}

func TestHandlerFailures(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	tests := []struct {
		name    string
		handler dns.HandlerFunc
		want    error
	}{
		{"error", func(context.Context, dns.Query) (dns.Answer, error) {
			return dns.Answer{Kind: dns.Addresses, Addrs: ips("10.0.0.1")}, boom
		}, boom},
		{"panic", func(context.Context, dns.Query) (dns.Answer, error) { panic("boom") }, dns.ErrHandlerFailed},
		{"goexit", func(context.Context, dns.Query) (dns.Answer, error) {
			runtime.Goexit()

			return dns.Answer{}, nil
		}, dns.ErrHandlerFailed},
		{"unknown kind", func(context.Context, dns.Query) (dns.Answer, error) {
			return dns.Answer{Kind: 9}, nil
		}, dns.ErrHandlerFailed},
		{"timeout", func(ctx context.Context, _ dns.Query) (dns.Answer, error) {
			<-ctx.Done()

			return dns.Answer{}, ctx.Err()
		}, context.DeadlineExceeded},
		{"late answer", func(ctx context.Context, _ dns.Query) (dns.Answer, error) {
			<-ctx.Done()

			return dns.Answer{Kind: dns.Addresses, Addrs: ips("10.0.0.1")}, nil
		}, context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// One slot: the second query shows that the first gave it back. A TCP
			// query gives it back before the response is written.
			opts := []dns.Option{dns.WithConcurrency(1)}
			if errors.Is(tt.want, context.DeadlineExceeded) {
				opts = append(opts, dns.WithTimeout(1))
			}

			s := start(t, tt.handler, opts...)
			c := s.dial(t, "tcp")

			for id := range uint16(2) {
				m := ask(t, c, query{id: id, name: "api.example.test"})
				e := <-s.events

				if m.RCode != dnsmessage.RCodeServerFailure || len(m.Answers) != 0 ||
					e.Outcome != dns.OutcomeFailed || !errors.Is(e.Err, tt.want) {
					t.Fatalf("rcode %v, event %+v", m.RCode, e)
				}
			}
		})
	}
}

// longQuestion is a question for a name of three labels of 63 bytes and one of
// last: 192+last bytes in text form.
func longQuestion(last int) []byte {
	var b []byte

	for _, n := range []int{63, 63, 63, last} {
		b = append(b, byte(n))
		b = append(b, strings.Repeat("a", n)...)
	}

	return append(b, 0, 0, 1, 0, 1)
}

func TestLongestName(t *testing.T) {
	t.Parallel()

	var got atomic.Int32

	s := start(t, dns.HandlerFunc(func(_ context.Context, q dns.Query) (dns.Answer, error) {
		got.Store(int32(len(q.Name)))

		return dns.Answer{Kind: dns.NoData}, nil
	}))
	c := s.dial(t, "udp")
	send(t, c, append([]byte{0, 7, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, longQuestion(61)...))

	if m := unpack(t, read(t, c)); m.RCode != dnsmessage.RCodeSuccess || got.Load() != 253 {
		t.Errorf("rcode %v, name of %d bytes", m.RCode, got.Load())
	}
}

// A name in an additional record may be a compression pointer.
func TestAdditionalWithPointerName(t *testing.T) {
	t.Parallel()

	s := start(t, answering(dns.Answer{Kind: dns.NoData}, nil))
	c := s.dial(t, "udp")

	msg := query{id: 7, name: "api.example.test"}.pack(t)
	msg[11] = 1 // one additional record
	// The name of the question, then type A, class IN, TTL 0 and no data.
	msg = append(msg, 0xC0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 0)
	send(t, c, msg)

	if m := unpack(t, read(t, c)); m.RCode != dnsmessage.RCodeSuccess {
		t.Errorf("rcode %v", m.RCode)
	}
}

// blocking holds every query for a name starting with "slow" until released.
func blocking() (h dns.Handler, entered chan struct{}, release chan struct{}) {
	entered, release = make(chan struct{}, 10), make(chan struct{})
	h = dns.HandlerFunc(func(ctx context.Context, q dns.Query) (dns.Answer, error) {
		if strings.HasPrefix(q.Name, "slow") {
			entered <- struct{}{}

			select {
			case <-release:
			case <-ctx.Done():
				return dns.Answer{}, ctx.Err()
			}
		}

		return dns.Answer{Kind: dns.NoData}, nil
	})

	return h, entered, release
}

func TestSlowHandlerDoesNotBlock(t *testing.T) {
	t.Parallel()

	for _, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			t.Parallel()

			h, entered, release := blocking()
			s := start(t, h)
			c := s.dial(t, network)

			send(t, c, query{id: 1, name: "slow.example.test"}.pack(t))
			<-entered
			// Same socket or connection, answered while the first waits.
			ask(t, c, query{id: 2, name: "fast.example.test"})
			close(release)

			if m := unpack(t, read(t, c)); m.ID != 1 {
				t.Errorf("got response %d", m.ID)
			}
		})
	}
}

func TestConcurrencyLimit(t *testing.T) {
	t.Parallel()

	h, entered, release := blocking()
	s := start(t, h, dns.WithConcurrency(1))
	udp, tcp := s.dial(t, "udp"), s.dial(t, "tcp")

	send(t, udp, query{id: 1, name: "slow.example.test"}.pack(t))
	<-entered

	// UDP: dropped.
	send(t, udp, query{id: 2, name: "fast.example.test"}.pack(t))

	if e := <-s.events; e.Outcome != dns.OutcomeLimited || e.Query.Name != "fast.example.test" || e.Query.Type != typeA {
		t.Errorf("event %+v", e)
	}

	// The listener has its own limit, and refuses over it.
	send(t, tcp, query{id: 3, name: "slow.example.test"}.pack(t))
	<-entered

	if m := ask(t, tcp, query{id: 4, name: "fast.example.test"}); m.RCode != dnsmessage.RCodeRefused {
		t.Errorf("over the TCP limit: rcode %v", m.RCode)
	}

	close(release)

	if m := unpack(t, read(t, udp)); m.ID != 1 {
		t.Errorf("got response %d, want the first", m.ID)
	}
}

func TestRateLimit(t *testing.T) {
	t.Parallel()

	var nanos atomic.Int64

	s := start(t, answering(dns.Answer{Kind: dns.NoData}, nil),
		dns.WithRateLimit(1, 2), dns.WithClock(func() time.Time { return time.Unix(0, nanos.Load()) }))
	udp, tcp := s.dial(t, "udp"), s.dial(t, "tcp")

	// A message that is dropped does not count.
	send(t, udp, []byte{0, 1, 2})
	<-s.events

	ask(t, udp, query{id: 1, name: "a.example.test"})
	// A message that gets an error response counts too.
	ask(t, udp, query{id: 2, name: "single"})
	<-s.events
	<-s.events

	send(t, udp, query{id: 3, name: "b.example.test"}.pack(t))

	if e := <-s.events; e.Outcome != dns.OutcomeLimited || e.Query.Name != "b.example.test" {
		t.Fatalf("third query: event %+v", e)
	}

	// The listener has its own bucket.
	for id := range uint16(2) {
		ask(t, tcp, query{id: id, name: "a.example.test"})
		<-s.events
	}

	nanos.Add(int64(time.Second))
	ask(t, udp, query{id: 4, name: "c.example.test"})
	<-s.events

	// dropped reports whether the next UDP query is over the limit.
	dropped := func() bool {
		t.Helper()
		send(t, udp, query{id: 5, name: "d.example.test"}.pack(t))

		if e := <-s.events; e.Outcome == dns.OutcomeLimited {
			return true
		}

		read(t, udp)

		return false
	}

	// A long pause saves up no more than the burst.
	nanos.Add(int64(time.Hour))

	for i, want := range []bool{false, false, true} {
		if got := dropped(); got != want {
			t.Errorf("after an hour, query %d: dropped %v", i+1, got)
		}
	}

	// A clock set back and forth earns nothing twice.
	nanos.Add(-int64(10 * time.Second))

	if !dropped() {
		t.Error("clock set back: want the limit to hold")
	}

	nanos.Add(int64(10 * time.Second))

	if !dropped() {
		t.Error("clock set forth again: want the limit to hold")
	}
}

func TestObserverPanic(t *testing.T) {
	t.Parallel()

	s := start(t, answering(dns.Answer{Kind: dns.NoData}, nil),
		dns.WithObserver(func(dns.Event) { panic("boom") }))
	c := s.dial(t, "udp")

	for id := range uint16(3) {
		ask(t, c, query{id: id, name: "single"})
		ask(t, c, query{id: id + 10, name: "api.example.test"})
	}
}

func TestQueryAddresses(t *testing.T) {
	t.Parallel()

	for _, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			t.Parallel()

			s := start(t, dns.Arrival(nil))
			c := s.dial(t, network)

			m := ask(t, c, query{id: 1, name: "api.example.test"})
			if !slices.Equal(addresses(m), ips("127.0.0.1")) {
				t.Errorf("addresses %v", addresses(m))
			}

			e := <-s.events
			if e.Query.Local.String() != s.addr || e.Query.Remote.String() != c.LocalAddr().String() ||
				e.Outcome != dns.OutcomeAnswered || e.Query.Name != "api.example.test" || e.Query.Type != typeA {
				t.Errorf("event %+v", e)
			}
		})
	}
}

func TestMaxConns(t *testing.T) {
	t.Parallel()

	s := start(t, answering(dns.Answer{Kind: dns.NoData}, nil), dns.WithMaxConns(1))
	first := s.dial(t, "tcp")
	ask(t, first, query{id: 1, name: "api.example.test"})
	<-s.events

	second := s.dial(t, "tcp")
	if _, err := second.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("second connection: %v, want EOF", err)
	}

	if e := <-s.events; e.Outcome != dns.OutcomeLimited || !e.Query.Remote.IsValid() {
		t.Errorf("event %+v", e)
	}

	ask(t, first, query{id: 2, name: "api.example.test"})
}

func TestServeEnds(t *testing.T) {
	t.Parallel()

	t.Run("waits for the handler", func(t *testing.T) {
		t.Parallel()

		var returned atomic.Bool

		entered := make(chan struct{})
		s, err := dns.NewServer(dns.HandlerFunc(func(ctx context.Context, _ dns.Query) (dns.Answer, error) {
			close(entered)
			<-ctx.Done()
			returned.Store(true)

			return dns.Answer{}, ctx.Err()
		}))
		if err != nil {
			t.Fatal(err)
		}

		l, pc := listen(t)
		_ = l.Close()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)

		go func() { done <- s.ServePacket(ctx, pc) }()

		c := server{addr: pc.LocalAddr().String()}.dial(t, "udp")
		send(t, c, query{id: 1, name: "api.example.test"}.pack(t))
		<-entered
		cancel()

		if err := <-done; !errors.Is(err, context.Canceled) || !returned.Load() {
			t.Errorf("returned %v, handler returned %v", err, returned.Load())
		}

		if _, _, err := pc.ReadFrom(nil); !errors.Is(err, net.ErrClosed) {
			t.Errorf("socket not closed: %v", err)
		}
	})

	t.Run("socket or listener closed by the caller", func(t *testing.T) {
		t.Parallel()

		s, err := dns.NewServer(dns.Arrival(nil))
		if err != nil {
			t.Fatal(err)
		}

		l, pc := listen(t)
		_, _ = l.Close(), pc.Close()

		if err := s.Serve(t.Context(), l); !errors.Is(err, net.ErrClosed) {
			t.Errorf("Serve: %v", err)
		}

		if err := s.ServePacket(t.Context(), pc); !errors.Is(err, net.ErrClosed) {
			t.Errorf("ServePacket: %v", err)
		}
	})

	t.Run("zero server", func(t *testing.T) {
		t.Parallel()

		var s dns.Server

		l, pc := listen(t)
		if err := s.Serve(t.Context(), l); !errors.Is(err, dns.ErrNoHandler) {
			t.Errorf("Serve: %v", err)
		}

		if err := s.ServePacket(t.Context(), pc); !errors.Is(err, dns.ErrNoHandler) {
			t.Errorf("ServePacket: %v", err)
		}
	})
}

func TestNewServerErrors(t *testing.T) {
	t.Parallel()

	if _, err := dns.NewServer(nil); !errors.Is(err, dns.ErrNoHandler) {
		t.Errorf("nil handler: %v", err)
	}

	for name, opt := range map[string]dns.Option{
		"zero rate":     dns.WithRateLimit(0, 1),
		"NaN rate":      dns.WithRateLimit(math.NaN(), 1),
		"infinite rate": dns.WithRateLimit(math.Inf(1), 1),
		"zero burst":    dns.WithRateLimit(1, 0),
		"concurrency":   dns.WithConcurrency(0),
		"connections":   dns.WithMaxConns(0),
		"idle timeout":  dns.WithIdleTimeout(0),
		"write timeout": dns.WithWriteTimeout(0),
		"timeout":       dns.WithTimeout(-1),
		"nil clock":     dns.WithClock(nil),
	} {
		if _, err := dns.NewServer(dns.Arrival(nil), opt); !errors.Is(err, dns.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
