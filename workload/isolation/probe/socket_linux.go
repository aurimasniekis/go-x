package probe

import (
	"encoding/binary"
	"fmt"
	"syscall"
)

const (
	familyVsock = 40     // AF_VSOCK, which syscall does not define
	allProtos   = 0x0003 // ETH_P_ALL
)

// openSocket creates a socket of the kind and closes it again. It tries the
// native system call interface only.
func openSocket(kind Kind, ipv6 bool) error {
	var domain, typ, proto int
	switch {
	case kind == Vsock:
		domain, typ = familyVsock, syscall.SOCK_STREAM
	case kind == Packet:
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], allProtos)
		domain, typ, proto = syscall.AF_PACKET, syscall.SOCK_RAW, int(binary.NativeEndian.Uint16(b[:]))
	case ipv6:
		domain, typ, proto = syscall.AF_INET6, syscall.SOCK_RAW, syscall.IPPROTO_ICMPV6
	default:
		domain, typ, proto = syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP
	}
	fd, err := syscall.Socket(domain, typ|syscall.SOCK_CLOEXEC, proto)
	if err != nil {
		return fmt.Errorf("create socket: %w", err)
	}
	// The socket exists, which is the answer; closing it cannot change that.
	_ = syscall.Close(fd)
	return nil
}
