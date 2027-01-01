package dns_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/network/dns"
)

// resolver is Go's own resolver, sending everything to s. It records the
// networks it used.
func resolver(s server) (r *net.Resolver, networks func() []string) {
	var (
		mu   sync.Mutex
		used []string
	)

	r = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			mu.Lock()
			used = append(used, network[:3])
			mu.Unlock()

			var d net.Dialer

			return d.DialContext(ctx, network[:3]+"4", s.addr)
		},
	}

	return r, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(used)
	}
}

func TestNetResolver(t *testing.T) {
	t.Parallel()

	big := many(150)
	s := start(t, dns.Zone(map[string][]netip.Addr{
		"api.example.test": ips("10.0.0.1", "fd00::1"),
		"big.example.test": big,
	}, nil))

	t.Run("both families", func(t *testing.T) {
		t.Parallel()

		r, _ := resolver(s)

		got, err := r.LookupNetIP(t.Context(), "ip", "API.example.test.")
		if err != nil {
			t.Fatal(err)
		}

		for i := range got {
			got[i] = got[i].Unmap()
		}

		slices.SortFunc(got, netip.Addr.Compare)

		if !slices.Equal(got, ips("10.0.0.1", "fd00::1")) {
			t.Errorf("got %v", got)
		}
	})

	t.Run("truncated, then TCP", func(t *testing.T) {
		t.Parallel()

		r, networks := resolver(s)

		got, err := r.LookupNetIP(t.Context(), "ip4", "big.example.test.")
		if err != nil {
			t.Fatal(err)
		}

		if len(got) != len(big) || !slices.Contains(networks(), "udp") || !slices.Contains(networks(), "tcp") {
			t.Errorf("%d addresses over %v", len(got), networks())
		}
	})

	t.Run("no such name", func(t *testing.T) {
		t.Parallel()

		r, _ := resolver(s)
		_, err := r.LookupNetIP(t.Context(), "ip4", "gone.example.test.")

		var de *net.DNSError
		if !errors.As(err, &de) || !de.IsNotFound {
			t.Errorf("got %v", err)
		}
	})
}
