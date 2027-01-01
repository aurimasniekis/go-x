package dns_test

import (
	"context"
	"io"
	"net"
	"net/netip"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/aurimasniekis/go-x/network/dns"
)

// once runs fail the first time it is called after armed is set.
type once struct {
	armed atomic.Bool
	fail  func()
}

func (o *once) maybe() {
	if o.armed.CompareAndSwap(true, false) {
		o.fail()
	}
}

type faultyRand struct{ once }

func (r *faultyRand) Read(b []byte) (int, error) {
	r.maybe()
	clear(b)

	return len(b), nil
}

var _ io.Reader = (*faultyRand)(nil)

// lookupInTime fails instead of hanging if a lock or a lookup was left behind.
func lookupInTime(tb testing.TB, f *dns.Forwarder, name string) ([]netip.Addr, error) {
	tb.Helper()

	ctx, cancel := context.WithTimeout(tb.Context(), 30*time.Second)
	defer cancel()

	type outcome struct {
		addrs []netip.Addr
		err   error
	}

	done := make(chan outcome, 1)

	go func() {
		addrs, err := f.LookupNetIP(ctx, "ip4", name)
		done <- outcome{addrs, err}
	}()

	select {
	case o := <-done:
		return o.addrs, o.err
	case <-ctx.Done():
		tb.Fatal("the lookup hangs")

		return nil, nil
	}
}

func TestForwarderRandPanics(t *testing.T) {
	t.Parallel()

	for name, fail := range map[string]func(){
		"panic":  func() { panic("broken") },
		"goexit": runtime.Goexit,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := startUpstream(t, addressesOf(60, "192.0.2.1"))
			r := &faultyRand{once{fail: fail}}
			f := forwarder(t, []dns.ForwarderOption{dns.WithRand(r), dns.WithMaxLookups(1)}, u.addr)

			r.armed.Store(true)

			_, err := lookupInTime(t, f, host)
			wantError(t, err, dns.ErrUpstream)

			addrs, err := lookupInTime(t, f, host)
			if err != nil {
				t.Fatal(err)
			}

			wantAddrs(t, addrs, "192.0.2.1")
		})
	}
}

func TestForwarderClockPanics(t *testing.T) {
	t.Parallel()

	for name, fail := range map[string]func(){
		"panic":  func() { panic("broken") },
		"goexit": runtime.Goexit,
	} {
		// The clock is read when an answer arrives, in the lookup's goroutine,
		// and when a cached one is looked at, in the caller's.
		for _, cached := range []bool{false, true} {
			t.Run(name+" cached "+strconv.FormatBool(cached), func(t *testing.T) {
				t.Parallel()

				u := startUpstream(t, addressesOf(60, "192.0.2.1"))
				clock := &once{fail: fail}
				f := forwarder(t, []dns.ForwarderOption{
					dns.WithMaxLookups(1), dns.WithForwarderClock(func() time.Time {
						clock.maybe()

						return time.Unix(1_000_000, 0)
					}),
				}, u.addr)

				if cached {
					lookup(t, f, "ip4", host)
				}

				clock.armed.Store(true)

				_, err := lookupInTime(t, f, host)
				wantError(t, err, dns.ErrUpstream)

				addrs, err := lookupInTime(t, f, host)
				if err != nil {
					t.Fatal(err)
				}

				wantAddrs(t, addrs, "192.0.2.1")
			})
		}
	}
}

// The resolvers after silent ones are asked before the lookup times out.
func TestForwarderReachesLaterResolvers(t *testing.T) {
	t.Parallel()

	var resolvers []netip.AddrPort

	var mute []*upstream

	for range 4 {
		u := startUpstream(t, silent)
		mute = append(mute, u)
		resolvers = append(resolvers, u.addr)
	}

	good := startUpstream(t, addressesOf(60, "192.0.2.1"))
	f := forwarder(t, []dns.ForwarderOption{
		dns.WithAttemptTimeout(time.Minute), dns.WithLookupTimeout(3 * time.Second),
	}, append(resolvers, good.addr)...)

	wantAddrs(t, lookup(t, f, "ip4", host), "192.0.2.1")

	for i, u := range mute {
		if u.count() != 1 {
			t.Errorf("silent resolver %d asked %q", i, u.queries())
		}
	}
}

// A resolver that takes the TCP connection and says nothing ends with the lookup.
func TestForwarderSilentOverTCP(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	answer := addressesOf(60, "192.0.2.1")
	u := startUpstream(t, func(q dnsmessage.Message, tcp bool) [][]byte {
		switch {
		case q.Questions[0].Name.String() != host+".":
			return answer(q, tcp)
		case tcp:
			<-release

			return nil
		}

		m := response(q)
		m.Truncated = true

		return [][]byte{pack(m)}
	})

	// Runs before the upstream's own cleanup, which waits for its handlers.
	t.Cleanup(func() { close(release) })

	f := forwarder(t, []dns.ForwarderOption{
		dns.WithMaxLookups(1), dns.WithAttemptTimeout(time.Minute), dns.WithLookupTimeout(time.Second),
	}, u.addr)

	_, err := lookupInTime(t, f, host)
	wantError(t, err, dns.ErrUpstream)
	wantError(t, err, context.DeadlineExceeded)

	addrs, err := lookupInTime(t, f, "other.example.test")
	if err != nil {
		t.Fatal(err)
	}

	wantAddrs(t, addrs, "192.0.2.1")
}

// The socket of an attempt is closed after it, so its port can be bound again.
func TestForwarderClosesSockets(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		clients []string
	)

	// A resolver of its own, to see where the queries come from.
	var lc net.ListenConfig

	pc, err := lc.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	answer := addressesOf(60, "192.0.2.1")

	go func() {
		defer close(done)

		buf := make([]byte, 65535)

		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}

			var q dnsmessage.Message
			if err := q.Unpack(buf[:n]); err != nil {
				return
			}

			mu.Lock()
			clients = append(clients, from.String())
			mu.Unlock()

			_, _ = pc.WriteTo(answer(q, false)[0], from)
		}
	}()

	t.Cleanup(func() {
		_ = pc.Close()
		<-done
	})

	f := forwarder(t, []dns.ForwarderOption{dns.WithCacheSize(0)}, netip.MustParseAddrPort(pc.LocalAddr().String()))

	const lookups = 10

	for range lookups {
		lookup(t, f, "ip4", host)
	}

	mu.Lock()
	defer mu.Unlock()

	inUse := 0

	for _, addr := range clients {
		c, err := lc.ListenPacket(t.Context(), "udp4", addr)
		if err != nil {
			inUse++

			continue
		}

		_ = c.Close()
	}

	// Another test may have been given one of the ports meanwhile, not most.
	if len(clients) != lookups || inUse > lookups/2 {
		t.Fatalf("%d of %d client ports still in use", inUse, len(clients))
	}
}

// At most 32 records are taken from each of the other two sections.
func TestForwarderOtherRecords(t *testing.T) {
	t.Parallel()

	ns := record("test.", 60, &dnsmessage.NSResource{NS: dnsmessage.MustNewName("ns.test.")})

	for name, tc := range map[string]struct {
		authorities, additionals int
		ok                       bool
	}{
		"32 authority":  {authorities: 32, ok: true},
		"33 authority":  {authorities: 33},
		"32 additional": {additionals: 32, ok: true},
		"33 additional": {additionals: 33},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := startUpstream(t, func(q dnsmessage.Message, _ bool) [][]byte {
				m := response(q)
				m.Answers = []dnsmessage.Resource{a(q.Questions[0].Name.String(), 60, "192.0.2.1")}

				for range tc.authorities {
					m.Authorities = append(m.Authorities, ns)
				}

				for range tc.additionals {
					m.Additionals = append(m.Additionals, ns)
				}

				return [][]byte{pack(m)}
			})
			f := forwarder(t, nil, u.addr)

			addrs, err := f.LookupNetIP(t.Context(), "ip4", host)
			if !tc.ok {
				wantError(t, err, dns.ErrUpstream)

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			wantAddrs(t, addrs, "192.0.2.1")
		})
	}
}
