package dns_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/aurimasniekis/go-x/network/dns"
)

// Serve a fixed table over UDP and TCP on one address, and ask it with Go's
// resolver.
func ExampleNewServer() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	server, err := dns.NewServer(dns.Zone(map[string][]netip.Addr{
		"db.internal.test": {netip.MustParseAddr("10.0.0.5")},
	}, nil))
	if err != nil {
		fmt.Println(err)

		return
	}

	var lc net.ListenConfig

	pc, err := lc.ListenPacket(ctx, "udp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)

		return
	}

	// A program serving real clients uses one port for both, such as 53.
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)

		return
	}

	done := make(chan error, 2)

	go func() { done <- server.ServePacket(ctx, pc) }()
	go func() { done <- server.Serve(ctx, l) }()

	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			addr := pc.LocalAddr().String()
			if strings.HasPrefix(network, "tcp") {
				addr = l.Addr().String()
			}

			var d net.Dialer

			return d.DialContext(ctx, network, addr)
		},
	}

	addrs, err := resolver.LookupNetIP(ctx, "ip4", "db.internal.test.")
	fmt.Println(addrs, err)

	cancel()

	for range 2 {
		if err := <-done; !errors.Is(err, context.Canceled) {
			fmt.Println(err)
		}
	}
	// Output: [10.0.0.5] <nil>
}

// A gateway answers the names it allows with its own address: the one the query
// arrived at.
func ExampleArrival() {
	handler := dns.Arrival(func(_ context.Context, q dns.Query) (bool, error) {
		return q.Name == "api.example.com", nil
	})

	for _, name := range []string{"api.example.com", "other.example.com"} {
		answer, err := handler.Resolve(context.Background(), dns.Query{
			Name:  name,
			Type:  1,
			Local: netip.MustParseAddrPort("172.20.0.2:53"),
		})
		fmt.Println(name, answer.Kind == dns.Addresses, answer.Addrs, err)
	}
	// Output:
	// api.example.com true [172.20.0.2] <nil>
	// other.example.com false [] <nil>
}

// Behind a published container port or a Kubernetes Service the arrival address
// is not the one the client asked. Answer with the configured address instead.
func ExampleHandlerFunc_fixedAddress() {
	public := netip.MustParseAddr("192.0.2.10")
	handler := dns.HandlerFunc(func(_ context.Context, q dns.Query) (dns.Answer, error) {
		if q.Name != "api.example.com" {
			return dns.Answer{Kind: dns.NameError}, nil
		}

		return dns.Answer{Kind: dns.Addresses, Addrs: []netip.Addr{public}}, nil
	})

	answer, err := handler.Resolve(context.Background(), dns.Query{
		Name:  "api.example.com",
		Type:  1,
		Local: netip.MustParseAddrPort("10.244.0.7:5353"), // after translation
	})
	fmt.Println(answer.Addrs, err)
	// Output: [192.0.2.10] <nil>
}

// A zone answers its own names, with one-label wildcards, and passes the rest
// to the next handler.
func ExampleZone() {
	next := dns.HandlerFunc(func(context.Context, dns.Query) (dns.Answer, error) {
		return dns.Answer{Kind: dns.NameError}, nil
	})
	zone := dns.Zone(map[string][]netip.Addr{
		"db.internal":    {netip.MustParseAddr("10.0.0.5")},
		"*.svc.internal": {netip.MustParseAddr("10.0.0.6")},
	}, next)

	for _, name := range []string{"db.internal", "web.svc.internal", "a.web.svc.internal"} {
		answer, err := zone.Resolve(context.Background(), dns.Query{Name: name, Type: 1})
		fmt.Println(name, answer.Addrs, err)
	}
	// Output:
	// db.internal [10.0.0.5] <nil>
	// web.svc.internal [10.0.0.6] <nil>
	// a.web.svc.internal [] <nil>
}

// Check a table that comes from configuration before giving it to Zone, which
// panics on a name it cannot hold.
func ExampleCheckZone() {
	err := dns.CheckZone(map[string][]netip.Addr{"printer": nil})
	fmt.Println(errors.Is(err, dns.ErrInvalidName))
	fmt.Println(err)
	// Output:
	// true
	// dns: invalid name: "printer"
}

// A handler is any function from a question to an answer. The observer reports
// what the server did with each message.
func ExampleHandlerFunc() {
	handler := dns.HandlerFunc(func(_ context.Context, q dns.Query) (dns.Answer, error) {
		if !strings.HasSuffix(q.Name, ".test") {
			return dns.Answer{}, nil // the zero Kind: no such name
		}

		return dns.Answer{Kind: dns.Addresses, Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}, nil
	})

	_, err := dns.NewServer(handler,
		dns.WithRateLimit(100, 200),
		dns.WithObserver(func(e dns.Event) {
			fmt.Println(e.Query.Name, e.Query.Type, e.Outcome)
		}),
	)
	fmt.Println(err)
	// Output: <nil>
}
