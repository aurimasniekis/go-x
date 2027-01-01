package dns_test

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/network/dns"
)

func TestZone(t *testing.T) {
	t.Parallel()

	records := map[string][]netip.Addr{
		"DB.Internal.":       ips("10.0.0.1"),
		"*.svc.internal":     ips("10.0.0.2"),
		"api.svc.internal":   ips("10.0.0.3"),
		"none.svc.internal":  nil,
		"*.example.internal": ips("fd00::1"),
	}
	next := answering(dns.Answer{Kind: dns.NoData, TTL: 1}, nil)
	withNext, alone := dns.Zone(records, next), dns.Zone(records, nil)
	records["db.internal"] = ips("192.0.2.1") // the table was copied

	tests := []struct {
		name string
		want []netip.Addr // nil: passed on
		none bool
	}{
		{name: "db.internal", want: ips("10.0.0.1")},
		{name: "web.svc.internal", want: ips("10.0.0.2")},
		{name: "api.svc.internal", want: ips("10.0.0.3")},
		{name: "none.svc.internal", none: true},
		{name: "a.b.svc.internal"},
		{name: "x.db.internal"},
		{name: "other.test"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			q := dns.Query{Name: tt.name, Type: typeA}

			got, err := withNext.Resolve(t.Context(), q)
			if err != nil {
				t.Fatal(err)
			}

			refused, err := alone.Resolve(t.Context(), q)
			if err != nil {
				t.Fatal(err)
			}

			switch {
			case tt.none:
				if got.Kind != dns.Addresses || len(got.Addrs) != 0 {
					t.Errorf("got %+v, want no addresses", got)
				}
			case tt.want != nil:
				if got.Kind != dns.Addresses || !slices.Equal(got.Addrs, tt.want) || !slices.Equal(refused.Addrs, tt.want) {
					t.Errorf("got %+v and %+v", got, refused)
				}
			default:
				if got.Kind != dns.NoData || got.TTL != 1 || refused.Kind != dns.NameError {
					t.Errorf("got %+v and %+v", got, refused)
				}
			}
		})
	}
}

func TestZoneNamesAbove(t *testing.T) {
	t.Parallel()

	records := map[string][]netip.Addr{"*.svc.internal": ips("10.0.0.1"), "a.b.example.test": ips("10.0.0.2")}
	gone := answering(dns.Answer{}, nil)
	found := answering(dns.Answer{Kind: dns.Addresses, Addrs: ips("10.0.0.9")}, nil)
	boom := errors.New("boom")

	tests := []struct {
		name  string
		next  dns.Handler
		query string
		want  dns.Kind
		err   error
	}{
		{"above a wildcard", nil, "svc.internal", dns.NoData, nil},
		{"above a name", nil, "b.example.test", dns.NoData, nil},
		{"two above a name", gone, "example.test", dns.NoData, nil},
		{"beside", nil, "c.example.test", dns.NameError, nil},
		{"next has it", found, "svc.internal", dns.Addresses, nil},
		{"next fails", answering(dns.Answer{}, boom), "svc.internal", dns.NameError, boom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := dns.Zone(records, tt.next).Resolve(t.Context(), dns.Query{Name: tt.query, Type: typeA})
			if got.Kind != tt.want || !errors.Is(err, tt.err) {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestZoneAnswerIsACopy(t *testing.T) {
	t.Parallel()

	zone := dns.Zone(map[string][]netip.Addr{"db.internal": ips("10.0.0.1")}, nil)

	for range 2 {
		got, err := zone.Resolve(t.Context(), dns.Query{Name: "db.internal", Type: typeA})
		if err != nil || !slices.Equal(got.Addrs, ips("10.0.0.1")) {
			t.Fatalf("got %+v, %v", got, err)
		}

		got.Addrs[0] = netip.MustParseAddr("192.0.2.1")
	}
}

func TestCheckZone(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a.", 127) + "test"
	tests := []struct {
		name string
		keys []string
		ok   bool
	}{
		{"names and wildcards", []string{"a.test", "*.a.test", "*.internal", "_x.a.test."}, true},
		{"single label", []string{"localhost"}, false},
		{"empty", []string{""}, false},
		{"bare wildcard", []string{"*"}, false},
		{"wildcard inside", []string{"a.*.test"}, false},
		{"two wildcards", []string{"*.*.test"}, false},
		{"partial wildcard", []string{"a*.test"}, false},
		{"not ASCII", []string{"b\xc3\xbccher.test"}, false},
		{"two dots", []string{"a..test"}, false},
		{"too long", []string{long}, false},
		{"253 bytes", []string{strings.Repeat("a.", 124) + "teste"}, true},
		{"254 bytes", []string{strings.Repeat("a.", 124) + "tester"}, false},
		{"reverse", []string{"*.in-addr.arpa"}, false},
		{"twice", []string{"a.test", "A.test."}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			records := map[string][]netip.Addr{}
			for _, k := range tt.keys {
				records[k] = nil
			}

			err := dns.CheckZone(maps.Clone(records))
			if (err == nil) != tt.ok || (err != nil && !errors.Is(err, dns.ErrInvalidName)) {
				t.Errorf("CheckZone(%q) = %v", tt.keys, err)
			}

			defer func() {
				if v := recover(); (v == nil) != tt.ok {
					t.Errorf("Zone(%q) panicked with %v", tt.keys, v)
				}
			}()

			dns.Zone(records, nil)
		})
	}
}

func TestArrival(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	allow := func(_ context.Context, q dns.Query) (bool, error) {
		switch q.Name {
		case "broken.example.test":
			return true, boom
		case "denied.example.test":
			return false, nil
		}

		return true, nil
	}

	tests := []struct {
		name, query, local string
		want               dns.Answer
		err                error
	}{
		{"IPv4", "a.example.test", "10.0.0.1:53", dns.Answer{Kind: dns.Addresses, Addrs: ips("10.0.0.1")}, nil},
		{"IPv6", "a.example.test", "[fd00::1]:53", dns.Answer{Kind: dns.Addresses, Addrs: ips("fd00::1")}, nil},
		{"denied", "denied.example.test", "10.0.0.1:53", dns.Answer{Kind: dns.NameError}, nil},
		{"allow fails", "broken.example.test", "10.0.0.1:53", dns.Answer{}, boom},
		{"unspecified IPv4", "a.example.test", "0.0.0.0:53", dns.Answer{}, dns.ErrNoArrivalAddress},
		{"unspecified IPv6", "a.example.test", "[::]:53", dns.Answer{}, dns.ErrNoArrivalAddress},
		{"unknown", "a.example.test", "", dns.Answer{}, dns.ErrNoArrivalAddress},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			q := dns.Query{Name: tt.query, Type: typeA}
			if tt.local != "" {
				q.Local = netip.MustParseAddrPort(tt.local)
			}

			got, err := dns.Arrival(allow).Resolve(t.Context(), q)
			if !errors.Is(err, tt.err) || got.Kind != tt.want.Kind || !slices.Equal(got.Addrs, tt.want.Addrs) {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}
