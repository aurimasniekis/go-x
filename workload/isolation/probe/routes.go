package probe

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"
	"net/netip"
	"strconv"
	"strings"
)

// The route tables of Linux, and the flags of their entries.
const (
	routeFile4 = "/proc/net/route"
	routeFile6 = "/proc/net/ipv6_route"

	flagUp      = 0x0001
	flagGateway = 0x0002
	flagReject  = 0x0200
)

var errRouteTable = errors.New("probe: unreadable route table")

type route struct {
	iface   string
	prefix  netip.Prefix
	gateway bool // it goes by a gateway
}

// routes lists the usable routes that lead to addr. It reads the main table:
// rules and other tables of policy routing are not seen.
func (p prober) routes(addr netip.Addr) ([]string, error) {
	addr = addr.Unmap().WithZone("")
	all, err := p.routeTable(addr)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, r := range all {
		if r.prefix.Contains(addr) {
			found = append(found, r.prefix.String()+" on "+r.iface)
		}
	}
	return found, nil
}

// routeTable reads the usable routes of the address family of addr.
func (p prober) routeTable(addr netip.Addr) ([]route, error) {
	file, parse := routeFile6, parseRoutes6
	if addr.Is4() {
		file, parse = routeFile4, parseRoutes4
	}
	data, err := p.readFile(file)
	if err != nil {
		return nil, fmt.Errorf("read routes: %w", err)
	}
	return parse(string(data))
}

// usable reports whether a route with these flags carries packets.
func usable(iface string, flags uint64) bool {
	return iface != "lo" && flags&flagUp != 0 && flags&flagReject == 0
}

// parseRoutes4 reads /proc/net/route, whose addresses are the hexadecimal form
// of a 32-bit word in the byte order of the machine.
func parseRoutes4(table string) ([]route, error) {
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	if !strings.HasPrefix(lines[0], "Iface") {
		return nil, fmt.Errorf("%w: no header", errRouteTable)
	}
	var all []route
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) < 8 {
			return nil, fmt.Errorf("%w: short line", errRouteTable)
		}
		dest, err1 := strconv.ParseUint(f[1], 16, 32)
		flags, err2 := strconv.ParseUint(f[3], 16, 32)
		mask, err3 := strconv.ParseUint(f[7], 16, 32)
		if err := errors.Join(err1, err2, err3); err != nil {
			return nil, fmt.Errorf("%w: %w", errRouteTable, err)
		}
		if !usable(f[0], flags) {
			continue
		}
		var b [4]byte
		binary.NativeEndian.PutUint32(b[:], uint32(dest))
		prefix := netip.PrefixFrom(netip.AddrFrom4(b), bits.OnesCount32(uint32(mask)))
		all = append(all, route{iface: f[0], prefix: prefix, gateway: flags&flagGateway != 0})
	}
	return all, nil
}

// parseRoutes6 reads /proc/net/ipv6_route, which has no header.
func parseRoutes6(table string) ([]route, error) {
	var all []route
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) < 10 {
			return nil, fmt.Errorf("%w: short line", errRouteTable)
		}
		dest, err1 := hex.DecodeString(f[0])
		length, err2 := strconv.ParseUint(f[1], 16, 8)
		flags, err3 := strconv.ParseUint(f[8], 16, 32)
		if err := errors.Join(err1, err2, err3); err != nil {
			return nil, fmt.Errorf("%w: %w", errRouteTable, err)
		}
		if len(dest) != 16 || length > 128 {
			return nil, fmt.Errorf("%w: bad destination", errRouteTable)
		}
		if usable(f[9], flags) {
			prefix := netip.PrefixFrom(netip.AddrFrom16([16]byte(dest)), int(length))
			all = append(all, route{iface: f[9], prefix: prefix, gateway: flags&flagGateway != 0})
		}
	}
	return all, nil
}
