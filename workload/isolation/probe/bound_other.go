//go:build !linux

package probe

import "net/netip"

// openBound cannot tell anything on this system.
func openBound(bool, link, variant, netip.AddrPort) (boundSocket, error) { return nil, errUnsupported }

func ipv6Neighbors(netip.Addr, []link) (map[string]neighbor, error) { return nil, errUnsupported }
