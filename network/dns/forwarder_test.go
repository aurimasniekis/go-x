package dns_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/aurimasniekis/go-x/network/dns"
)

const host = "api.example.test"

var (
	_ dns.Handler = (*dns.Forwarder)(nil)
	// The method set of a gateway's resolver, which *net.Resolver has too.
	_ interface {
		LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	} = (*dns.Forwarder)(nil)
)

// testClock is a clock the test moves.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

func newClock() *testClock { return &testClock{now: time.Unix(1_000_000, 0)} }

func forwarder(tb testing.TB, opts []dns.ForwarderOption, resolvers ...netip.AddrPort) *dns.Forwarder {
	tb.Helper()

	f, err := dns.NewForwarder(resolvers, opts...)
	if err != nil {
		tb.Fatal(err)
	}

	return f
}

func lookup(tb testing.TB, f *dns.Forwarder, network, name string) []netip.Addr {
	tb.Helper()

	addrs, err := f.LookupNetIP(tb.Context(), network, name)
	if err != nil {
		tb.Fatalf("LookupNetIP(%q, %q): %v", network, name, err)
	}

	return addrs
}

func wantAddrs(tb testing.TB, got []netip.Addr, want ...string) {
	tb.Helper()

	if !slices.Equal(got, ips(want...)) {
		tb.Fatalf("addresses %v, want %v", got, want)
	}
}

// dnsError asserts that err is a *net.DNSError that matches sentinel.
func dnsError(tb testing.TB, err, sentinel error) *net.DNSError {
	tb.Helper()

	if !errors.Is(err, sentinel) {
		tb.Fatalf("error %v, want %v", err, sentinel)
	}

	dnsErr, ok := errors.AsType[*net.DNSError](err)
	if !ok {
		tb.Fatalf("error %T is not a *net.DNSError", err)
	}

	return dnsErr
}

func wantError(tb testing.TB, err, sentinel error) {
	tb.Helper()

	_ = dnsError(tb, err, sentinel)
}

func TestForwarderTrailingDot(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, addressesOf(60, "192.0.2.1", "2001:db8::1"))
	f := forwarder(t, nil, u.addr)

	// The gateway's form first, then the others: one entry per type.
	for _, name := range []string{host + ".", host, "API.Example.Test."} {
		wantAddrs(t, lookup(t, f, "ip", name), "192.0.2.1", "2001:db8::1")
	}

	want := []string{"udp " + host + ". A", "udp " + host + ". AAAA"}
	if got := u.queries(); !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

func TestForwarderNetworksAndLiterals(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, addressesOf(60, "192.0.2.1", "2001:db8::1"))
	f := forwarder(t, nil, u.addr)

	wantAddrs(t, lookup(t, f, "ip4", host), "192.0.2.1")
	wantAddrs(t, lookup(t, f, "ip6", host), "2001:db8::1")

	// A single label is a name too.
	wantAddrs(t, lookup(t, f, "ip4", "db."), "192.0.2.1")

	asked := u.count()

	wantAddrs(t, lookup(t, f, "ip", "10.1.2.3"), "10.1.2.3")
	wantAddrs(t, lookup(t, f, "ip6", "::1"), "::1")

	_, err := f.LookupNetIP(t.Context(), "ip6", "10.1.2.3")
	wantError(t, err, dns.ErrNotFound)

	if _, err := f.LookupNetIP(t.Context(), "tcp", host); !errors.As(err, new(net.UnknownNetworkError)) {
		t.Fatalf("network tcp: %v", err)
	}

	long := strings.Repeat("abcdefghij.", 23) + "test"
	for _, name := range []string{"", ".", "a..b", "a.b..", "bücher.test", "a b.test", long} {
		_, err := f.LookupNetIP(t.Context(), "ip", name)
		wantError(t, err, dns.ErrInvalidName)
	}

	if u.count() != asked {
		t.Fatalf("asked %q for literals and bad names", u.queries())
	}
}

func TestForwarderOneFamilyFails(t *testing.T) {
	t.Parallel()

	answer := addressesOf(60, "192.0.2.1")
	u := startUpstream(t, func(q dnsmessage.Message, tcp bool) [][]byte {
		if q.Questions[0].Type == dnsmessage.TypeAAAA {
			return failing(dnsmessage.RCodeServerFailure)(q, tcp)
		}

		if strings.HasPrefix(q.Questions[0].Name.String(), "v6only.") {
			return [][]byte{pack(response(q))}
		}

		return answer(q, tcp)
	})
	f := forwarder(t, nil, u.addr)

	wantAddrs(t, lookup(t, f, "ip", host), "192.0.2.1")

	// Nothing of one family and a failure of the other is not "no such host".
	_, err := f.LookupNetIP(t.Context(), "ip", "v6only.example.test")
	if e := dnsError(t, err, dns.ErrUpstream); e.IsNotFound || !e.IsTemporary {
		t.Fatalf("error %+v", e)
	}
}

func TestForwarderSeveralResolvers(t *testing.T) {
	t.Parallel()

	garbage := func(q dnsmessage.Message, _ bool) [][]byte {
		b := pack(response(q))
		b[7] = 1 // claims an answer that is not there

		return [][]byte{b}
	}
	referral := func(q dnsmessage.Message, _ bool) [][]byte {
		m := response(q)
		m.RecursionAvailable = false
		m.Authorities = []dnsmessage.Resource{record("test.", 60, &dnsmessage.NSResource{
			NS: dnsmessage.MustNewName("ns.test."),
		})}

		return [][]byte{pack(m)}
	}
	badVersion := func(q dnsmessage.Message, _ bool) [][]byte {
		m := response(q)

		var h dnsmessage.ResourceHeader
		if err := h.SetEDNS0(1232, 16, false); err != nil {
			panic(err)
		}

		m.Additionals = []dnsmessage.Resource{{Header: h, Body: &dnsmessage.OPTResource{}}}

		return [][]byte{pack(m)}
	}

	for name, first := range map[string]replies{
		"silent":         silent,
		"server failure": failing(dnsmessage.RCodeServerFailure),
		"refused":        failing(dnsmessage.RCodeRefused),
		"format error":   failing(dnsmessage.RCodeFormatError),
		"malformed":      garbage,
		"referral":       referral,
		"extended code":  badVersion,
		"closed port":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			broken := closedPort(t)
			if first != nil {
				broken = startUpstream(t, first).addr
			}

			good := startUpstream(t, addressesOf(60, "192.0.2.1"))
			f := forwarder(t, []dns.ForwarderOption{
				dns.WithAttemptTimeout(500 * time.Millisecond), dns.WithLookupTimeout(time.Minute),
			}, broken, good.addr)

			wantAddrs(t, lookup(t, f, "ip4", host), "192.0.2.1")

			if good.count() != 1 {
				t.Fatalf("second resolver asked %q", good.queries())
			}
		})
	}
}

func TestForwarderAllResolversFail(t *testing.T) {
	t.Parallel()

	one := startUpstream(t, failing(dnsmessage.RCodeServerFailure))
	two := startUpstream(t, failing(dnsmessage.RCodeRefused))
	f := forwarder(t, nil, one.addr, two.addr)

	for range 2 {
		_, err := f.LookupNetIP(t.Context(), "ip4", host)
		wantError(t, err, dns.ErrUpstream)
	}

	// Each resolver is tried twice per lookup, and a failure is not cached.
	if one.count() != 4 || two.count() != 4 {
		t.Fatalf("asked %d and %d times, want 4 each", one.count(), two.count())
	}
}

func TestForwarderLookupTimeout(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, silent)
	f := forwarder(t, []dns.ForwarderOption{dns.WithLookupTimeout(100 * time.Millisecond)}, u.addr)

	_, err := f.LookupNetIP(t.Context(), "ip4", host)
	if e := dnsError(t, err, dns.ErrUpstream); !e.IsTimeout || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error %+v", e)
	}
}

func TestForwarderFirstAnswerCounts(t *testing.T) {
	t.Parallel()

	one := startUpstream(t, failing(dnsmessage.RCodeNameError))
	two := startUpstream(t, addressesOf(60, "192.0.2.1"))
	f := forwarder(t, nil, one.addr, two.addr)

	_, err := f.LookupNetIP(t.Context(), "ip", host)
	if e := dnsError(t, err, dns.ErrNotFound); !e.IsNotFound || e.IsTemporary {
		t.Fatalf("error %+v", e)
	}

	if two.count() != 0 {
		t.Fatalf("asked the second resolver after NXDOMAIN: %q", two.queries())
	}
}

// keptFor asserts that the answer for host is served from the cache until just
// before d, and asked for again at d.
func keptFor(tb testing.TB, f *dns.Forwarder, u *upstream, clock *testClock, d time.Duration) {
	tb.Helper()

	ask := func() { _, _ = f.LookupNetIP(tb.Context(), "ip4", host) }
	ask()

	before := u.count()

	if d > 0 {
		clock.Add(d - time.Millisecond)
		ask()

		if u.count() != before {
			tb.Fatalf("asked again before %v", d)
		}

		clock.Add(time.Millisecond)
	}

	ask()

	if u.count() != before+1 {
		tb.Fatalf("not asked again after %v", d)
	}
}

func TestForwarderTTL(t *testing.T) {
	t.Parallel()

	bounds := dns.WithTTLBounds(0, time.Minute)

	for name, tc := range map[string]struct {
		ttl  uint32
		opts []dns.ForwarderOption
		want time.Duration
	}{
		"as answered":        {ttl: 60, want: time.Minute},
		"default minimum":    {ttl: 0, want: dns.DefaultMinTTL},
		"default maximum":    {ttl: 86400, want: dns.DefaultMaxTTL},
		"highest bit is 0":   {ttl: 1 << 31, want: dns.DefaultMinTTL},
		"own maximum":        {ttl: 600, opts: []dns.ForwarderOption{bounds}, want: time.Minute},
		"zero is not cached": {ttl: 0, opts: []dns.ForwarderOption{bounds}, want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := startUpstream(t, addressesOf(tc.ttl, "192.0.2.1"))
			clock := newClock()
			f := forwarder(t, append(tc.opts, dns.WithForwarderClock(clock.Now)), u.addr)

			keptFor(t, f, u, clock, tc.want)
		})
	}
}

func TestForwarderClockGoingBack(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, addressesOf(60, "192.0.2.1"))
	clock := newClock()
	f := forwarder(t, []dns.ForwarderOption{dns.WithForwarderClock(clock.Now)}, u.addr)

	lookup(t, f, "ip4", host)
	clock.Add(-time.Second)
	lookup(t, f, "ip4", host)

	if u.count() != 2 {
		t.Fatalf("asked %d times, want 2", u.count())
	}
}

func TestForwarderNegativeCache(t *testing.T) {
	t.Parallel()

	negative := func(rcode dnsmessage.RCode, authorities ...dnsmessage.Resource) replies {
		return func(q dnsmessage.Message, _ bool) [][]byte {
			m := response(q)
			m.RCode, m.Authorities = rcode, authorities

			return [][]byte{pack(m)}
		}
	}

	const nx, ok = dnsmessage.RCodeNameError, dnsmessage.RCodeSuccess

	for name, tc := range map[string]struct {
		handle replies
		opts   []dns.ForwarderOption
		want   time.Duration
	}{
		"name error, SOA TTL":   {handle: negative(nx, soa("example.test.", 10, 20)), want: 10 * time.Second},
		"no data, SOA minimum":  {handle: negative(ok, soa("test.", 20, 10)), want: 10 * time.Second},
		"default cap":           {handle: negative(nx, soa(".", 3600, 3600)), want: dns.DefaultNegativeTTL},
		"no SOA":                {handle: negative(nx)},
		"SOA of another zone":   {handle: negative(nx, soa("other.test.", 10, 10))},
		"turned off":            {handle: negative(nx, soa("test.", 10, 10)), opts: []dns.ForwarderOption{dns.WithNegativeTTL(0)}},
		"not raised to min TTL": {handle: negative(nx, soa("test.", 2, 2)), want: 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := startUpstream(t, tc.handle)
			clock := newClock()
			f := forwarder(t, append(tc.opts, dns.WithForwarderClock(clock.Now)), u.addr)

			keptFor(t, f, u, clock, tc.want)

			_, err := f.LookupNetIP(t.Context(), "ip4", host)
			wantError(t, err, dns.ErrNotFound)
		})
	}
}

func TestForwarderCacheIsBounded(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, addressesOf(60, "192.0.2.1"))
	f := forwarder(t, []dns.ForwarderOption{dns.WithCacheSize(2)}, u.addr)

	asks := func(name string, want bool) {
		t.Helper()

		before := u.count()
		lookup(t, f, "ip4", name)

		if got := u.count() != before; got != want {
			t.Fatalf("%s: asked upstream %v, want %v", name, got, want)
		}
	}

	asks("a.test", true)
	asks("b.test", true)
	asks("a.test", false) // a is now the most recently used
	asks("c.test", true)  // and b makes room
	asks("a.test", false)
	asks("c.test", false)
	asks("b.test", true)

	off := forwarder(t, []dns.ForwarderOption{dns.WithCacheSize(0)}, u.addr)
	before := u.count()

	lookup(t, off, "ip4", host)
	lookup(t, off, "ip4", host)

	if u.count() != before+2 {
		t.Fatal("a cache of size 0 kept an answer")
	}
}

func TestForwarderReturnsCopies(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, addressesOf(60, "192.0.2.1"))
	f := forwarder(t, nil, u.addr)

	for range 3 {
		addrs := lookup(t, f, "ip4", host)
		wantAddrs(t, addrs, "192.0.2.1")

		addrs[0] = netip.MustParseAddr("127.0.0.1")
	}
}

// joined reports when its holder starts to wait: Done is first called by the
// select that waits for the lookup.
type joined struct {
	context.Context //nolint:containedctx // it is the context under test

	once    sync.Once
	waiting *sync.WaitGroup
}

func (j *joined) Done() <-chan struct{} {
	j.once.Do(j.waiting.Done)

	return j.Context.Done()
}

func TestForwarderOneLookupPerName(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	u := startUpstream(t, held(release, addressesOf(60, "192.0.2.1")))
	// Without a cache, only waiting for the same lookup can spare a query.
	f := forwarder(t, []dns.ForwarderOption{
		dns.WithCacheSize(0), dns.WithAttemptTimeout(time.Minute),
		dns.WithLookupTimeout(time.Minute),
	}, u.addr)

	const callers = 50

	var starting, waiting, done sync.WaitGroup

	leaving, leave := context.WithCancel(t.Context())
	first := make(chan error, 1)

	// The caller that starts the lookup leaves; the others still get it.
	starting.Add(1)

	go func() {
		_, err := f.LookupNetIP(&joined{Context: leaving, waiting: &starting}, "ip4", host) //nolint:contextcheck // wraps leaving
		first <- err
	}()

	starting.Wait()
	waiting.Add(callers)

	for range callers {
		done.Go(func() {
			addrs, err := f.LookupNetIP(&joined{Context: t.Context(), waiting: &waiting}, "ip4", host+".")
			if err != nil || !slices.Equal(addrs, ips("192.0.2.1")) {
				t.Errorf("got %v, %v", addrs, err)
			}
		})
	}

	waiting.Wait()
	leave()
	wantError(t, <-first, context.Canceled)
	close(release)
	done.Wait()

	if u.count() != 1 {
		t.Fatalf("asked %q, want one query", u.queries())
	}
}

func TestForwarderMaxLookups(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	u := startUpstream(t, held(release, addressesOf(60, "192.0.2.1")))
	f := forwarder(t, []dns.ForwarderOption{
		dns.WithMaxLookups(1), dns.WithAttemptTimeout(time.Minute),
		dns.WithLookupTimeout(time.Minute),
	}, u.addr)

	var waiting, done sync.WaitGroup

	waiting.Add(1)
	done.Go(func() {
		if _, err := f.LookupNetIP(&joined{Context: t.Context(), waiting: &waiting}, "ip4", host); err != nil {
			t.Error(err)
		}
	})
	waiting.Wait()

	_, err := f.LookupNetIP(t.Context(), "ip4", "other.example.test")
	if e := dnsError(t, err, dns.ErrBusy); !e.IsTemporary {
		t.Fatalf("error %+v", e)
	}

	close(release)
	done.Wait()

	wantAddrs(t, lookup(t, f, "ip4", "other.example.test"), "192.0.2.1")
}

func TestForwarderEndedContext(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, addressesOf(60, "192.0.2.1"))
	f := forwarder(t, nil, u.addr)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := f.LookupNetIP(ctx, "ip", host)
	wantError(t, err, context.Canceled)

	if u.count() != 0 {
		t.Fatalf("started a lookup for an ended context: %q", u.queries())
	}
}

// Datagrams that do not answer the query are ignored; the answer after them
// counts.
func TestForwarderForgedAnswers(t *testing.T) {
	t.Parallel()

	forged := func(change func(*dnsmessage.Message)) func(dnsmessage.Message) []byte {
		return func(q dnsmessage.Message) []byte {
			m := response(q)
			m.Answers = []dnsmessage.Resource{a(q.Questions[0].Name.String(), 60, "198.51.100.66")}
			change(&m)

			return pack(m)
		}
	}

	for name, forge := range map[string]func(dnsmessage.Message) []byte{
		"wrong ID":   forged(func(m *dnsmessage.Message) { m.ID++ }),
		"wrong name": forged(func(m *dnsmessage.Message) { m.Questions[0].Name = dnsmessage.MustNewName("evil.example.test.") }),
		"wrong type": forged(func(m *dnsmessage.Message) { m.Questions[0].Type = dnsmessage.TypeAAAA }),
		"wrong class": forged(func(m *dnsmessage.Message) {
			m.Questions[0].Class = dnsmessage.ClassCHAOS
		}),
		"no question":   forged(func(m *dnsmessage.Message) { m.Questions = nil }),
		"two questions": forged(func(m *dnsmessage.Message) { m.Questions = append(m.Questions, m.Questions[0]) }),
		"a query":       forged(func(m *dnsmessage.Message) { m.Response = false }),
		"other opcode":  forged(func(m *dnsmessage.Message) { m.OpCode = 2 }),
		"too large": forged(func(m *dnsmessage.Message) {
			for range 100 {
				m.Answers = append(m.Answers, a(m.Questions[0].Name.String(), 60, "198.51.100.66"))
			}
		}),
		"too short": func(dnsmessage.Message) []byte { return []byte{1, 2, 3} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			answer := addressesOf(60, "192.0.2.1")
			u := startUpstream(t, func(q dnsmessage.Message, tcp bool) [][]byte {
				return append([][]byte{forge(q)}, answer(q, tcp)...)
			})
			f := forwarder(t, nil, u.addr)

			wantAddrs(t, lookup(t, f, "ip4", host), "192.0.2.1")
		})
	}
}

func TestForwarderOtherSource(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	other, err := lc.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = other.Close() })

	// The third party learns the port that was asked from, and its answer, right
	// in everything but its source, is sent first.
	answer := addressesOf(60, "192.0.2.1")
	forged := addressesOf(60, "198.51.100.66")

	relay, err := lc.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		buf := make([]byte, 65535)

		n, client, err := relay.ReadFrom(buf)
		if err != nil {
			return
		}

		var q dnsmessage.Message
		if err := q.Unpack(buf[:n]); err != nil {
			t.Error(err)

			return
		}

		_, _ = other.WriteTo(forged(q, false)[0], client)
		_, _ = relay.WriteTo(answer(q, false)[0], client)
	}()

	t.Cleanup(func() {
		_ = relay.Close()
		<-done
	})

	f := forwarder(t, nil, netip.MustParseAddrPort(relay.LocalAddr().String()))

	wantAddrs(t, lookup(t, f, "ip4", host), "192.0.2.1")
}

func TestForwarderTruncated(t *testing.T) {
	t.Parallel()

	var large []string
	for i := range 40 {
		large = append(large, "192.0.2."+strconv.Itoa(i))
	}

	answer := addressesOf(60, large...)
	u := startUpstream(t, func(q dnsmessage.Message, tcp bool) [][]byte {
		if !tcp {
			m := response(q)
			m.Truncated = true
			// What a truncated answer holds is not used.
			m.Answers = []dnsmessage.Resource{a(q.Questions[0].Name.String(), 60, "198.51.100.66")}

			return [][]byte{pack(m)}
		}

		return answer(q, tcp)
	})
	f := forwarder(t, nil, u.addr)

	// At most 32 addresses of a type are kept.
	wantAddrs(t, lookup(t, f, "ip4", host), large[:32]...)

	want := []string{"tcp " + host + ". A", "udp " + host + ". A"}
	if got := u.queries(); !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

func TestForwarderUnusableTCP(t *testing.T) {
	t.Parallel()

	answer := addressesOf(60, "192.0.2.1")

	for name, change := range map[string]func(q dnsmessage.Message) []byte{
		"wrong ID": func(q dnsmessage.Message) []byte {
			q.ID++

			return answer(q, true)[0]
		},
		"still truncated": func(q dnsmessage.Message) []byte {
			m := response(q)
			m.Truncated = true

			return pack(m)
		},
		"over 16 KiB": func(q dnsmessage.Message) []byte {
			return append(answer(q, true)[0], make([]byte, 16<<10)...)
		},
		"too short": func(dnsmessage.Message) []byte { return []byte{1} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := startUpstream(t, func(q dnsmessage.Message, tcp bool) [][]byte {
				if !tcp {
					m := response(q)
					m.Truncated = true

					return [][]byte{pack(m)}
				}

				return [][]byte{change(q)}
			})
			f := forwarder(t, nil, u.addr)

			_, err := f.LookupNetIP(t.Context(), "ip4", host)
			wantError(t, err, dns.ErrUpstream)
		})
	}
}

func TestForwarderRecords(t *testing.T) {
	t.Parallel()

	const name = host + "."

	chain := func(n int) []dnsmessage.Resource {
		var out []dnsmessage.Resource

		from := name
		for i := range n {
			to := "c" + strconv.Itoa(i) + ".test."
			out = append(out, cname(from, 60, to))
			from = to
		}

		return append(out, a(from, 60, "192.0.2.1"))
	}
	repeated := func(n int) []dnsmessage.Resource {
		return slices.Repeat([]dnsmessage.Resource{a(name, 60, "192.0.2.1")}, n)
	}

	for label, tc := range map[string]struct {
		answers []dnsmessage.Resource
		want    []string
		err     error
	}{
		"chain of 8": {answers: chain(8), want: []string{"192.0.2.1"}},
		"chain of 9": {answers: chain(9), err: dns.ErrUpstream},
		"chain in any order, other case": {
			answers: []dnsmessage.Resource{
				a("B.test.", 60, "192.0.2.2"), cname("a.TEST.", 60, "b.test."), cname(name, 60, "A.test."),
			},
			want: []string{"192.0.2.2"},
		},
		"loop":        {answers: []dnsmessage.Resource{cname(name, 60, "a.test."), cname("a.test.", 60, name)}, err: dns.ErrUpstream},
		"two targets": {answers: []dnsmessage.Resource{cname(name, 60, "a.test."), cname(name, 60, "b.test.")}, err: dns.ErrUpstream},
		"other names are ignored": {
			answers: []dnsmessage.Resource{a("evil.test.", 60, "198.51.100.66"), a(name, 60, "192.0.2.1")},
			want:    []string{"192.0.2.1"},
		},
		"nothing for the end of the chain": {
			answers: []dnsmessage.Resource{cname(name, 60, "a.test."), a(name, 60, "198.51.100.66")},
			err:     dns.ErrNotFound,
		},
		"duplicates":       {answers: repeated(2), want: []string{"192.0.2.1"}},
		"128 records":      {answers: repeated(128), want: []string{"192.0.2.1"}},
		"129 records":      {answers: repeated(129), err: dns.ErrUpstream},
		"mapped is not v6": {answers: []dnsmessage.Resource{a(name, 60, "::ffff:127.0.0.1")}, err: dns.ErrNotFound},
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			u := startUpstream(t, func(q dnsmessage.Message, tcp bool) [][]byte {
				m := response(q)
				m.Answers = tc.answers

				// Over TCP, so that the size of a datagram does not decide.
				if !tcp {
					m.Truncated, m.Answers = true, nil
				}

				return [][]byte{pack(m)}
			})
			f := forwarder(t, nil, u.addr)

			network := "ip4"
			if label == "mapped is not v6" {
				network = "ip6"
			}

			addrs, err := f.LookupNetIP(t.Context(), network, host)
			if tc.err != nil {
				wantError(t, err, tc.err)

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			wantAddrs(t, addrs, tc.want...)
		})
	}
}

func TestForwarderChainTTL(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, func(q dnsmessage.Message, _ bool) [][]byte {
		m := response(q)
		m.Answers = []dnsmessage.Resource{
			cname(q.Questions[0].Name.String(), 10, "a.test."), a("a.test.", 600, "192.0.2.1"),
		}

		return [][]byte{pack(m)}
	})
	clock := newClock()
	f := forwarder(t, []dns.ForwarderOption{dns.WithForwarderClock(clock.Now)}, u.addr)

	keptFor(t, f, u, clock, 10*time.Second)
}

// Private addresses are returned as they are: refusing them is the dialer's job.
func TestForwarderPrivateAddresses(t *testing.T) {
	t.Parallel()

	u := startUpstream(t, addressesOf(60, "10.0.0.5", "127.0.0.1", "169.254.169.254", "fd00::5"))
	f := forwarder(t, nil, u.addr)

	wantAddrs(t, lookup(t, f, "ip", host), "10.0.0.5", "127.0.0.1", "169.254.169.254", "fd00::5")
}

type failingRand struct{}

func (failingRand) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func TestForwarderRand(t *testing.T) {
	t.Parallel()

	var ids sync.Map

	answer := addressesOf(60, "192.0.2.1")
	u := startUpstream(t, func(q dnsmessage.Message, tcp bool) [][]byte {
		ids.Store(q.ID, true)

		return answer(q, tcp)
	})

	f := forwarder(t, []dns.ForwarderOption{dns.WithRand(bytes.NewReader([]byte{0x12, 0x34}))}, u.addr)
	lookup(t, f, "ip4", host)

	if _, ok := ids.Load(uint16(0x1234)); !ok {
		t.Fatal("the message ID does not come from WithRand")
	}

	broken := forwarder(t, []dns.ForwarderOption{dns.WithRand(failingRand{})}, u.addr)
	_, err := broken.LookupNetIP(t.Context(), "ip4", host)
	wantError(t, err, dns.ErrUpstream)

	if u.count() != 1 {
		t.Fatalf("asked %q without a message ID", u.queries())
	}
}

func TestNewForwarderErrors(t *testing.T) {
	t.Parallel()

	good := netip.MustParseAddrPort("192.0.2.53:53")

	if _, err := dns.NewForwarder(nil); !errors.Is(err, dns.ErrNoResolver) {
		t.Errorf("no resolvers: %v", err)
	}

	for name, resolvers := range map[string][]netip.AddrPort{
		"zero":        {{}},
		"no port":     {netip.MustParseAddrPort("192.0.2.53:0")},
		"unspecified": {netip.MustParseAddrPort("0.0.0.0:53")},
		"multicast":   {netip.MustParseAddrPort("224.0.0.251:5353")},
		"nine":        slices.Repeat([]netip.AddrPort{good}, 9),
	} {
		if _, err := dns.NewForwarder(resolvers); !errors.Is(err, dns.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, opt := range map[string]dns.ForwarderOption{
		"cache size":      dns.WithCacheSize(-1),
		"minimum TTL":     dns.WithTTLBounds(-1, time.Second),
		"maximum TTL":     dns.WithTTLBounds(0, 0),
		"TTL order":       dns.WithTTLBounds(time.Minute, time.Second),
		"negative TTL":    dns.WithNegativeTTL(-1),
		"attempt timeout": dns.WithAttemptTimeout(0),
		"lookup timeout":  dns.WithLookupTimeout(0),
		"max lookups":     dns.WithMaxLookups(0),
		"clock":           dns.WithForwarderClock(nil),
		"rand":            dns.WithRand(nil),
	} {
		if _, err := dns.NewForwarder([]netip.AddrPort{good}, opt); !errors.Is(err, dns.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestZeroForwarder(t *testing.T) {
	t.Parallel()

	var f dns.Forwarder

	_, err := f.LookupNetIP(t.Context(), "ip", host)
	wantError(t, err, dns.ErrNoResolver)

	if _, err := f.Resolve(t.Context(), dns.Query{Name: host, Type: typeA}); !errors.Is(err, dns.ErrNoResolver) {
		t.Fatalf("Resolve: %v", err)
	}
}

// A forwarder given to a server by mistake must look nothing up for its clients.
func TestForwarderAsHandlerByMistake(t *testing.T) {
	t.Parallel()

	for name, wire := range map[string]func(*dns.Forwarder) dns.Handler{
		"server": func(f *dns.Forwarder) dns.Handler { return f },
		"zone next": func(f *dns.Forwarder) dns.Handler {
			return dns.Zone(map[string][]netip.Addr{"db.internal.test": ips("10.0.0.5")}, f)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := startUpstream(t, addressesOf(60, "192.0.2.1"))
			f := forwarder(t, nil, u.addr)
			s := start(t, wire(f))

			// An answer already cached for the gateway is not given out either.
			lookup(t, f, "ip", host)
			asked := u.count()

			for _, network := range []string{"udp", "tcp"} {
				for _, name := range []string{host, "secret.attacker.test"} {
					for _, qtype := range []uint16{typeA, typeAAAA, typeTXT, typeHTTPS} {
						m := ask(t, s.dial(t, network), query{id: 7, name: name, qtype: qtype})
						if rcode(m) != dnsmessage.RCodeNameError || len(m.Answers) != 0 {
							t.Fatalf("%s %d: %v, %v", name, qtype, rcode(m), addresses(m))
						}
					}
				}
			}

			if u.count() != asked {
				t.Fatalf("looked up for a client: %q", u.queries())
			}
		})
	}
}

func TestForwarderServedNames(t *testing.T) {
	t.Parallel()

	answer := addressesOf(60, "192.0.2.1")
	u := startUpstream(t, func(q dnsmessage.Message, tcp bool) [][]byte {
		switch q.Questions[0].Name.String() {
		case "broken.example.test.":
			return failing(dnsmessage.RCodeServerFailure)(q, tcp)
		case "gone.example.test.":
			return failing(dnsmessage.RCodeNameError)(q, tcp)
		}

		return answer(q, tcp)
	})
	clock := newClock()
	f := forwarder(t, []dns.ForwarderOption{
		dns.WithForwarderClock(clock.Now),
		dns.WithServedNames(func(_ context.Context, q dns.Query) (bool, error) {
			if q.Name == "error.example.test" {
				return false, errors.New("policy unavailable")
			}

			return strings.HasSuffix(q.Name, ".example.test"), nil
		}),
	}, u.addr)

	resolve := func(name string, qtype uint16) (dns.Answer, error) {
		return f.Resolve(t.Context(), dns.Query{Name: name, Type: qtype})
	}

	got, err := resolve(host, typeA)
	if err != nil || got.Kind != dns.Addresses || got.TTL != time.Minute || !slices.Equal(got.Addrs, ips("192.0.2.1")) {
		t.Fatalf("got %+v, %v", got, err)
	}

	clock.Add(20 * time.Second)

	if got, err = resolve(strings.ToUpper(host)+".", typeA); err != nil || got.TTL != 40*time.Second {
		t.Fatalf("cached: %+v, %v", got, err)
	}

	for name, tc := range map[string]struct {
		name  string
		qtype uint16
		want  dns.Kind
	}{
		"no address":   {host, typeAAAA, dns.NoData},
		"no such name": {"gone.example.test", typeA, dns.NameError},
		"not served":   {"attacker.test", typeA, dns.NameError},
		"not a name":   {"a..b", typeA, dns.NameError},
		"other type":   {host, typeTXT, dns.NoData},
	} {
		if got, err := resolve(tc.name, tc.qtype); err != nil || got.Kind != tc.want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}

	if _, err := resolve("error.example.test", typeA); err == nil {
		t.Error("an error of allow was dropped")
	}

	if _, err := resolve("broken.example.test", typeA); !errors.Is(err, dns.ErrUpstream) {
		t.Errorf("broken: %v", err)
	}

	for _, q := range u.queries() {
		if strings.Contains(q, "attacker") || strings.Contains(q, "error.") || strings.HasSuffix(q, "TXT") {
			t.Errorf("asked %q", q)
		}
	}

	// An answer that is not cached is sent with a TTL of zero, not the default.
	zero := startUpstream(t, addressesOf(0, "192.0.2.1"))
	g := forwarder(t, []dns.ForwarderOption{
		dns.WithTTLBounds(0, time.Minute),
		dns.WithServedNames(func(context.Context, dns.Query) (bool, error) { return true, nil }),
	}, zero.addr)

	if got, err := g.Resolve(t.Context(), dns.Query{Name: host, Type: typeA}); err != nil || got.TTL >= 0 {
		t.Fatalf("uncached: %+v, %v", got, err)
	}
}
