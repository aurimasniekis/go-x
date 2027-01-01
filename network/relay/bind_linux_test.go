//go:build linux && (amd64 || arm64)

package relay

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"testing"
	"unsafe"
)

// boundDevice returns the interface a socket is bound to.
func boundDevice(t *testing.T, s any) string {
	t.Helper()
	c, ok := s.(syscall.Conn)
	if !ok {
		t.Fatalf("no socket in %T", s)
	}
	raw, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var name [syscall.IFNAMSIZ]byte
	size := uint32(len(name))
	var errno syscall.Errno
	err = raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall6(syscall.SYS_GETSOCKOPT, fd, syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE,
			uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&size)), 0)
	})
	if err != nil || errno != 0 {
		t.Fatal(err, errno)
	}
	return string(bytes.TrimRight(name[:size], "\x00"))
}

// protocol returns the protocol a socket was made with.
func protocol(t *testing.T, s any) int {
	t.Helper()
	c, ok := s.(syscall.Conn)
	if !ok {
		t.Fatalf("no socket in %T", s)
	}
	raw, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int
	var optErr error
	err = raw.Control(func(fd uintptr) {
		got, optErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_PROTOCOL)
	})
	if err != nil || optErr != nil {
		t.Fatal(err, optErr)
	}
	return got
}

// The default sockets of the loopback address are bound to the loopback
// interface, as are the connections accepted on them.
func TestDefaultSocketsAreBound(t *testing.T) {
	t.Parallel()
	all, err := systemInterfaces()
	if err != nil {
		t.Fatal(err)
	}
	c := ClientConfig{Listen: netip.MustParseAddr("127.0.0.1"), DNS: true}
	if _, _, err := c.confine(all, canBindDevice); err != nil {
		t.Fatal(err)
	}
	l, err := c.ListenStream(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	pc, err := c.ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()

	dialed, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dialed.Close() }()
	accepted, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = accepted.Close() }()

	// A multipath listener's subflows need not inherit the binding.
	if got := protocol(t, l); got != syscall.IPPROTO_TCP {
		t.Errorf("TCP listener of protocol %d, want plain TCP", got)
	}

	device, _, err := findInterface(all, c.Listen)
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]any{"TCP": l, "UDP": pc, "accepted": accepted} {
		if got := boundDevice(t, s); got != device {
			t.Errorf("%s socket bound to %q, want %q", name, got, device)
		}
	}
}

func TestBindingFailureStopsListening(t *testing.T) {
	t.Parallel()
	c := ClientConfig{Listen: netip.MustParseAddr("127.0.0.1")}
	gone := []netInterface{{9, "nosuchdev0", prefixes("127.0.0.1/8")}}
	if _, _, err := c.confine(gone, canBindDevice); err != nil {
		t.Fatal(err)
	}
	l, err := c.ListenStream(t.Context(), "tcp", "127.0.0.1:0")
	if err == nil {
		_ = l.Close()
	}
	if !errors.Is(err, syscall.ENODEV) {
		t.Errorf("listen = %v, want ENODEV", err)
	}
}
