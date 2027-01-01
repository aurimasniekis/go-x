package dns_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/network/dns"
)

// exampleResolver serves a fixed table on a loopback port, in place of a real
// recursive resolver, until stop is called.
func exampleResolver(records map[string][]netip.Addr) (addr netip.AddrPort, stop func(), err error) {
	server, err := dns.NewServer(dns.Zone(records, nil))
	if err != nil {
		return addr, nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())

	var lc net.ListenConfig

	pc, err := lc.ListenPacket(ctx, "udp4", "127.0.0.1:0")
	if err != nil {
		cancel()

		return addr, nil, err
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = server.ServePacket(ctx, pc) // ends with ctx
	}()

	return netip.MustParseAddrPort(pc.LocalAddr().String()), func() {
		cancel()
		<-done
	}, nil
}

// A gateway looks up where to connect at resolvers of its own choice.
func ExampleNewForwarder() {
	resolver, stop, err := exampleResolver(map[string][]netip.Addr{
		"api.example.test": {netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("2001:db8::10")},
	})
	if err != nil {
		fmt.Println(err)

		return
	}
	defer stop()

	forwarder, err := dns.NewForwarder([]netip.AddrPort{resolver})
	if err != nil {
		fmt.Println(err)

		return
	}

	// A trailing dot is optional: no search domain is added either way.
	addrs, err := forwarder.LookupNetIP(context.Background(), "ip", "api.example.test.")
	fmt.Println(addrs, err)

	_, err = forwarder.LookupNetIP(context.Background(), "ip", "missing.example.test")
	fmt.Println(errors.Is(err, dns.ErrNotFound))
	// Output:
	// [192.0.2.10 2001:db8::10] <nil>
	// true
}

// The forwarder returns private addresses as it got them. Check the address at
// the moment of connecting, with netpolicy.
func ExampleForwarder_LookupNetIP() {
	resolver, stop, err := exampleResolver(map[string][]netip.Addr{
		"rebound.example.test": {netip.MustParseAddr("10.0.0.5")},
	})
	if err != nil {
		fmt.Println(err)

		return
	}
	defer stop()

	forwarder, err := dns.NewForwarder([]netip.AddrPort{resolver})
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx := context.Background()

	addrs, err := forwarder.LookupNetIP(ctx, "ip", "rebound.example.test")
	fmt.Println(addrs, err)

	var policy netpolicy.Policy // public addresses only

	// Control sees the literal address of every attempt, before it is made.
	dialer := net.Dialer{Control: policy.DialControl()}

	for _, addr := range addrs {
		conn, err := dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(addr, 443).String())
		if err == nil {
			_ = conn.Close()
		}

		fmt.Println(errors.Is(err, netpolicy.ErrBlockedAddress))
	}
	// Output:
	// [10.0.0.5] <nil>
	// true
}

// As a server's handler a Forwarder looks up only the names it is told to.
func ExampleForwarder_Resolve() {
	resolver, stop, err := exampleResolver(map[string][]netip.Addr{
		"mirror.example.test": {netip.MustParseAddr("192.0.2.20")},
		"other.example.test":  {netip.MustParseAddr("192.0.2.30")},
	})
	if err != nil {
		fmt.Println(err)

		return
	}
	defer stop()

	forwarder, err := dns.NewForwarder([]netip.AddrPort{resolver},
		dns.WithServedNames(func(_ context.Context, q dns.Query) (bool, error) {
			return q.Name == "mirror.example.test", nil
		}))
	if err != nil {
		fmt.Println(err)

		return
	}

	for _, name := range []string{"mirror.example.test", "other.example.test"} {
		answer, err := forwarder.Resolve(context.Background(), dns.Query{Name: name, Type: 1})
		fmt.Println(name, answer.Kind == dns.Addresses, answer.Addrs, err)
	}
	// Output:
	// mirror.example.test true [192.0.2.20] <nil>
	// other.example.test false [] <nil>
}
