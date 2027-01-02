package probe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"syscall"
	"unsafe"
)

// Socket options that syscall does not define.
const (
	soBindToIfindex = 62 // SO_BINDTOIFINDEX
	ipUnicastIf     = 50 // IP_UNICAST_IF
	ipv6UnicastIf   = 76 // IPV6_UNICAST_IF
	ipv6Pktinfo     = 50 // IPV6_PKTINFO
)

type socketLinux struct {
	fd      int
	tcp     bool
	started bool
	flags   int
	control []byte
	to      syscall.Sockaddr
}

// openBound creates a socket that is tied to l as v says.
func openBound(tcp bool, l link, v variant, dst netip.AddrPort) (boundSocket, error) {
	addr := dst.Addr()
	s := &socketLinux{tcp: tcp}
	domain := syscall.AF_INET
	if addr.Is4() {
		s.to = &syscall.SockaddrInet4{Port: int(dst.Port()), Addr: addr.As4()}
	} else {
		domain = syscall.AF_INET6
		to := &syscall.SockaddrInet6{Port: int(dst.Port()), Addr: addr.As16()}
		if addr.IsLinkLocalUnicast() {
			to.ZoneId = uint32(l.index)
		}
		s.to = to
	}
	typ := syscall.SOCK_DGRAM
	if tcp {
		typ = syscall.SOCK_STREAM
	}
	fd, err := syscall.Socket(domain, typ|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("create socket: %w", err)
	}
	s.fd = fd
	if err := s.tie(l, v, addr.Is4()); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *socketLinux) tie(l link, v variant, is4 bool) error {
	var err error
	switch v.how {
	case bindDevice:
		err = syscall.SetsockoptString(s.fd, syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, l.name)
	case bindIndex:
		err = syscall.SetsockoptInt(s.fd, syscall.SOL_SOCKET, soBindToIfindex, l.index)
	case bindUnicastIf:
		level, option := syscall.IPPROTO_IPV6, ipv6UnicastIf
		if is4 {
			level, option = syscall.IPPROTO_IP, ipUnicastIf
		}
		// Both options take the index in network byte order.
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], uint32(l.index))
		err = syscall.SetsockoptInt(s.fd, level, option, int(int32(binary.NativeEndian.Uint32(b[:]))))
	case bindPktinfo:
		s.control = pktinfo(l.index, is4)
	case bindZone: // the address carries it
	}
	if err != nil {
		return fmt.Errorf("choose interface %s: %w", l.name, err)
	}
	if v.dontRoute {
		if err := syscall.SetsockoptInt(s.fd, syscall.SOL_SOCKET, syscall.SO_DONTROUTE, 1); err != nil {
			return fmt.Errorf("set SO_DONTROUTE: %w", err)
		}
	}
	if v.msgDontRoute {
		s.flags = syscall.MSG_DONTROUTE
	}
	return nil
}

// pktinfo is the control message that sends a datagram from an interface.
func pktinfo(index int, is4 bool) []byte {
	level, typ, size := syscall.IPPROTO_IPV6, ipv6Pktinfo, syscall.SizeofInet6Pktinfo
	if is4 {
		level, typ, size = syscall.IPPROTO_IP, syscall.IP_PKTINFO, syscall.SizeofInet4Pktinfo
	}
	b := make([]byte, syscall.CmsgSpace(size))
	h := (*syscall.Cmsghdr)(unsafe.Pointer(&b[0]))
	h.Level, h.Type = int32(level), int32(typ)
	h.SetLen(syscall.CmsgLen(size))
	// struct in_pktinfo begins with the index; struct in6_pktinfo has it after
	// the source address.
	at := syscall.CmsgLen(0)
	if !is4 {
		at += 16
	}
	binary.NativeEndian.PutUint32(b[at:], uint32(index))
	return b
}

func (s *socketLinux) send() error {
	if !s.tcp {
		if err := syscall.Sendmsg(s.fd, []byte(boundPayload), s.control, s.to, s.flags); err != nil {
			return fmt.Errorf("send: %w", err)
		}
		return nil
	}
	if s.started {
		return nil
	}
	if err := syscall.Connect(s.fd, s.to); err != nil && !errors.Is(err, syscall.EINPROGRESS) {
		return fmt.Errorf("connect: %w", err)
	}
	s.started = true
	return nil
}

func (s *socketLinux) answer() answer {
	if !s.tcp || !s.started {
		return noAnswer
	}
	code, err := syscall.GetsockoptInt(s.fd, syscall.SOL_SOCKET, syscall.SO_ERROR)
	switch {
	case err != nil:
		return noAnswer
	case syscall.Errno(code) == syscall.ECONNREFUSED:
		return rejected
	case code != 0:
		return noAnswer
	}
	if _, err := syscall.Getpeername(s.fd); err != nil {
		return noAnswer
	}
	return connected
}

// close frees the descriptor. Nothing is lost when that fails.
func (s *socketLinux) close() { _ = syscall.Close(s.fd) }

// neighborDump returns the IPv6 neighbor table as netlink messages.
func neighborDump() ([]syscall.NetlinkMessage, error) {
	data, err := syscall.NetlinkRIB(syscall.RTM_GETNEIGH, syscall.AF_INET6)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNeighbours, err)
	}
	messages, err := syscall.ParseNetlinkMessage(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNeighbours, err)
	}
	return messages, nil
}

// ipv6Neighbors returns what the IPv6 neighbor table says of addr, by
// interface name.
func ipv6Neighbors(addr netip.Addr, links []link) (map[string]neighbor, error) {
	messages, err := neighborDump()
	if err != nil {
		return nil, err
	}
	found := map[string]neighbor{}
	for _, m := range messages {
		if m.Header.Type != syscall.RTM_NEWNEIGH {
			continue
		}
		index, ip, state, err := neighborEntry(m.Data)
		if err != nil {
			return nil, err
		}
		if ip != addr {
			continue
		}
		for _, l := range links {
			if l.index == index {
				found[l.name] = max(found[l.name], state)
			}
		}
	}
	return found, nil
}
