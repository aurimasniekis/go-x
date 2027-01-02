package probe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// IPv4 neighbors are read from /proc/net/arp. Linux has no such file for
// IPv6: its neighbor table is read with a netlink RTM_GETNEIGH request, which
// needs no capability (rtnetlink(7)).

const (
	arpFile = "/proc/net/arp"
	// arpComplete is ATF_COM: the entry has a hardware address.
	arpComplete = 0x02

	// The states of a netlink neighbor entry (linux/neighbor.h).
	nudIncomplete = 0x01
	nudReachable  = 0x02
	nudStale      = 0x04
	nudDelay      = 0x08
	nudProbe      = 0x10
	nudFailed     = 0x20
	nudPermanent  = 0x80

	ndmsgLen = 12 // struct ndmsg
	ndaDst   = 1  // NDA_DST
)

var errNeighbours = errors.New("probe: unreadable neighbor table")

// parseARP returns what /proc/net/arp says of addr, by interface name.
func parseARP(table string, addr netip.Addr) (map[string]neighbor, error) {
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	if !strings.HasPrefix(lines[0], "IP address") {
		return nil, fmt.Errorf("%w: no header", errNeighbours)
	}
	found := map[string]neighbor{}
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) < 6 {
			return nil, fmt.Errorf("%w: short line", errNeighbours)
		}
		ip, err1 := netip.ParseAddr(f[0])
		flags, err2 := strconv.ParseUint(f[2], 0, 32)
		if err := errors.Join(err1, err2); err != nil {
			return nil, fmt.Errorf("%w: %w", errNeighbours, err)
		}
		if ip != addr {
			continue
		}
		state := asked
		if flags&arpComplete != 0 {
			state = resolved
		}
		found[f[5]] = max(found[f[5]], state)
	}
	return found, nil
}

// neighborEntry reads the data of one netlink neighbor message: a struct
// ndmsg and its attributes.
func neighborEntry(data []byte) (index int, addr netip.Addr, state neighbor, err error) {
	if len(data) < ndmsgLen {
		return 0, netip.Addr{}, unlisted, fmt.Errorf("%w: short message", errNeighbours)
	}
	index = int(int32(binary.NativeEndian.Uint32(data[4:])))
	switch nud := binary.NativeEndian.Uint16(data[8:]); {
	case nud&(nudReachable|nudStale|nudDelay|nudProbe|nudPermanent) != 0:
		state = resolved
	case nud&(nudIncomplete|nudFailed) != 0:
		state = asked
	}
	for rest := data[ndmsgLen:]; len(rest) >= 4; {
		length := int(binary.NativeEndian.Uint16(rest))
		if length < 4 || length > len(rest) {
			return 0, netip.Addr{}, unlisted, fmt.Errorf("%w: bad attribute", errNeighbours)
		}
		if binary.NativeEndian.Uint16(rest[2:]) == ndaDst {
			ip, ok := netip.AddrFromSlice(rest[4:length])
			if !ok {
				return 0, netip.Addr{}, unlisted, fmt.Errorf("%w: bad address", errNeighbours)
			}
			addr = ip
		}
		rest = rest[min((length+3)&^3, len(rest)):]
	}
	return index, addr, state, nil
}
