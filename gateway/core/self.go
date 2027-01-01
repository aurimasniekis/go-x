package gateway

import (
	"fmt"
	"net"
	"net/netip"
	"sync"
	"syscall"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// selfAddresses is where the gateway is served.
type selfAddresses struct {
	mu    sync.RWMutex
	exact map[netip.AddrPort]struct{}
	ports map[uint16]struct{} // on every address of this machine
}

// add reports whether the address is new.
func (s *selfAddresses) add(a netip.AddrPort) bool {
	ip := a.Addr().Unmap().WithZone("")
	if !ip.IsValid() || a.Port() == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exact == nil {
		s.exact, s.ports = map[netip.AddrPort]struct{}{}, map[uint16]struct{}{}
	}
	if ip.IsUnspecified() {
		_, known := s.ports[a.Port()]
		s.ports[a.Port()] = struct{}{}
		return !known
	}
	exact := netip.AddrPortFrom(ip, a.Port())
	_, known := s.exact[exact]
	s.exact[exact] = struct{}{}
	return !known
}

// contains reports whether a connection to a would reach the gateway.
func (s *selfAddresses) contains(a netip.AddrPort) (bool, error) {
	ip := judgedAddr(a.Addr())
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.exact[netip.AddrPortFrom(ip, a.Port())]; ok {
		return true, nil
	}
	// An unspecified target reaches this machine on any of its addresses.
	if ip.IsUnspecified() {
		for e := range s.exact {
			if e.Port() == a.Port() {
				return true, nil
			}
		}
	}
	if _, ok := s.ports[a.Port()]; !ok {
		return false, nil
	}
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true, nil
	}
	local, err := net.InterfaceAddrs()
	if err != nil {
		return false, fmt.Errorf("gateway: addresses of this machine: %w", err)
	}
	for _, l := range local {
		if n, ok := l.(*net.IPNet); ok {
			if own, ok := netip.AddrFromSlice(n.IP); ok && own.Unmap() == ip {
				return true, nil
			}
		}
	}
	return false, nil
}

// judgedAddr is the IPv4 address inside a mapped or NAT64 one, else a without
// its zone.
func judgedAddr(a netip.Addr) netip.Addr {
	a = a.Unmap().WithZone("")
	if netip.MustParsePrefix("64:ff9b::/96").Contains(a) {
		b := a.As16()
		return netip.AddrFrom4([4]byte(b[12:]))
	}
	return a
}

// control checks the literal address of each connection attempt.
func (g *Gateway) control() func(network, address string, c syscall.RawConn) error {
	policy := g.netPolicy.DialControl()
	return func(network, address string, c syscall.RawConn) error {
		to, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("%w: %w", netpolicy.ErrBlockedAddress, err)
		}
		self, err := g.self.contains(to)
		if err != nil {
			return err
		}
		if self {
			return fmt.Errorf("%w: the gateway's own address %s", netpolicy.ErrBlockedAddress, to)
		}
		return policy(network, address, c)
	}
}
