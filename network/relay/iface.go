package relay

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
)

type netInterface struct {
	index    int
	name     string
	prefixes []netip.Prefix
}

// systemInterfaces lists the interfaces of this network namespace with their
// addresses.
func systemInterfaces() ([]netInterface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("relay: list interfaces: %w", err)
	}
	out := make([]netInterface, 0, len(all))
	for _, i := range all {
		addrs, err := i.Addrs()
		if err != nil {
			return nil, fmt.Errorf("relay: addresses of interface %s: %w", i.Name, err)
		}
		n := netInterface{index: i.Index, name: i.Name}
		for _, a := range addrs {
			if p, ok := prefixOf(a); ok {
				n.prefixes = append(n.prefixes, p)
			}
		}
		out = append(out, n)
	}
	return out, nil
}

// prefixOf converts an interface address, keeping the address itself.
func prefixOf(a net.Addr) (netip.Prefix, bool) {
	n, ok := a.(*net.IPNet)
	if !ok {
		return netip.Prefix{}, false
	}
	addr, ok := netip.AddrFromSlice(n.IP)
	if !ok {
		return netip.Prefix{}, false
	}
	ones, size := n.Mask.Size()
	if addr.Is4In6() {
		addr = addr.Unmap()
		if size == 128 {
			ones -= 96
		}
	}
	p := netip.PrefixFrom(addr, ones)
	return p, p.IsValid()
}

// findInterface returns the only interface that holds listen, and the network
// of that address on it. A zone of listen names the interface.
func findInterface(all []netInterface, listen netip.Addr) (string, netip.Prefix, error) {
	var names []string
	var found netip.Prefix
	zone, addr := listen.Zone(), listen.WithZone("")
	for _, i := range all {
		if zone != "" && i.name != zone {
			continue
		}
		at := slices.IndexFunc(i.prefixes, func(p netip.Prefix) bool { return p.Addr() == addr })
		if at >= 0 {
			names = append(names, i.name)
			found = i.prefixes[at].Masked()
		}
	}
	switch len(names) {
	case 0:
		return "", netip.Prefix{}, fmt.Errorf("%w: no interface holds the listen address %s", ErrInvalidConfig, listen)
	case 1:
		return names[0], found, nil
	default:
		return "", netip.Prefix{}, fmt.Errorf("%w: the listen address %s is on several interfaces, %v", ErrInvalidConfig, listen, names)
	}
}
