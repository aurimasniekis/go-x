package gateway

import (
	"net"
	"net/netip"
	"testing"
)

func TestUnspecifiedTargetIsSelf(t *testing.T) {
	t.Parallel()
	var s selfAddresses
	s.add(netip.MustParseAddrPort("192.0.2.1:3128"))
	for target, want := range map[string]bool{
		"0.0.0.0:3128": true, "[::]:3128": true, "[::ffff:0.0.0.0]:3128": true,
		"0.0.0.0:3129": false, "192.0.2.2:3128": false,
	} {
		if got, err := s.contains(netip.MustParseAddrPort(target)); err != nil || got != want {
			t.Errorf("%s: %v, %v; want %v", target, got, err, want)
		}
	}
}

// Every address of this machine's interfaces counts for a listener on all.
func TestInterfaceAddressesAreSelf(t *testing.T) {
	t.Parallel()
	var s selfAddresses
	s.add(netip.MustParseAddrPort("0.0.0.0:3128"))
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	others := 0
	for _, a := range addresses {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if !ok {
			continue
		}
		if !ip.Unmap().IsLoopback() {
			others++
		}
		if got, err := s.contains(netip.AddrPortFrom(ip, 3128)); err != nil || !got {
			t.Errorf("%s: %v, %v", ip, got, err)
		}
	}
	if others == 0 {
		t.Log("only loopback addresses on this machine")
	}
	// An address kept for documentation is nobody's.
	if got, err := s.contains(netip.MustParseAddrPort("192.0.2.1:3128")); err != nil || got {
		t.Errorf("another machine: %v, %v", got, err)
	}
}
