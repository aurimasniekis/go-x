package probe

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"slices"
	"syscall"
	"testing"
	"time"
)

// Each way to tie a socket sets what it says: a missing option would leave a
// way out untried.
func TestTieSetsTheOptions(t *testing.T) {
	t.Parallel()

	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skip("no interface lo: ", err)
	}
	var swapped [4]byte
	binary.BigEndian.PutUint32(swapped[:], uint32(lo.Index))
	unicast := int(int32(binary.NativeEndian.Uint32(swapped[:])))

	for _, address := range []string{"127.0.0.1:9", "[::1]:9"} {
		dst := netip.MustParseAddrPort(address)
		level, unicastOption := syscall.IPPROTO_IPV6, ipv6UnicastIf
		if dst.Addr().Is4() {
			level, unicastOption = syscall.IPPROTO_IP, ipUnicastIf
		}
		for _, v := range variants(false, dst.Addr()) {
			made, err := openBound(false, link{index: lo.Index, name: lo.Name}, v, dst)
			if err != nil {
				t.Errorf("%s %+v: %v", address, v, err)
				continue
			}
			s, ok := made.(*socketLinux)
			if !ok {
				t.Fatalf("%T", made)
			}
			get := func(level, option int) int {
				value, err := syscall.GetsockoptInt(s.fd, level, option)
				if err != nil {
					t.Fatalf("%s %+v: %v", address, v, err)
				}
				return value
			}
			if got := get(syscall.SOL_SOCKET, syscall.SO_DONTROUTE) != 0; got != v.dontRoute {
				t.Errorf("%s %+v: SO_DONTROUTE %t", address, v, got)
			}
			if got := s.flags&syscall.MSG_DONTROUTE != 0; got != v.msgDontRoute {
				t.Errorf("%s %+v: MSG_DONTROUTE %t", address, v, got)
			}
			// The kernel shows the index of the device that either option set.
			bound := get(syscall.SOL_SOCKET, soBindToIfindex)
			if tied := v.how == bindDevice || v.how == bindIndex; tied != (bound == lo.Index) {
				t.Errorf("%s %+v: bound to %d", address, v, bound)
			}
			if got := get(level, unicastOption); (v.how == bindUnicastIf) != (got == unicast) {
				t.Errorf("%s %+v: unicast interface %#x", address, v, got)
			}
			if (v.how == bindPktinfo) != (s.control != nil) {
				t.Errorf("%s %+v: control message %t", address, v, s.control != nil)
			}
			s.close()
		}
	}
}

// A connection from a tied socket is reached only when it is established.
func TestBoundConnectOnLoopback(t *testing.T) {
	t.Parallel()

	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skip("no interface lo: ", err)
	}
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	p := system()
	p.interfaces = func() ([]net.Interface, error) {
		return []net.Interface{{Index: lo.Index, Name: lo.Name, Flags: net.FlagUp}}, nil
	}
	o := p.attempt(context.Background(), Target{Kind: BoundConnect, Address: l.Addr().String()}, 5*time.Second, prior{})
	if o.Outcome != Reached {
		t.Errorf("%s %s", o.Outcome, o.Detail)
	}
}

// io_uring creates a socket where it can be set up. A Unix socket stands in for
// vsock, which this machine may lack.
func TestRingSocket(t *testing.T) {
	t.Parallel()

	result, err := ringSocket(t.Context(), syscall.AF_UNIX)
	if err != nil {
		if vsockRefusal(err) {
			t.Skip("no io_uring here: ", err)
		}
		t.Fatal(err)
	}
	if result == -int32(syscall.EINVAL) {
		t.Skip("the kernel has no socket operation")
	}
	if result < 0 {
		t.Fatal(syscall.Errno(-result))
	}
	result, err = ringSocket(t.Context(), 12345)
	if err != nil || result != -int32(syscall.EAFNOSUPPORT) {
		t.Errorf("%d %v, want the error of the operation", result, err)
	}
}

func TestRingVsock(t *testing.T) {
	t.Parallel()

	gives := func(vsock, unix int32) func(context.Context, int) (int32, error) {
		return func(_ context.Context, family int) (int32, error) {
			if family == familyVsock {
				return vsock, nil
			}
			return unix, nil
		}
	}
	errno := func(e syscall.Errno) int32 { return -int32(e) }
	for name, tc := range map[string]struct {
		vsock, unix int32
		reached     bool
		refusal     bool
	}{
		"a socket":                  {vsock: 7, reached: true},
		"not permitted":             {vsock: errno(syscall.EPERM), refusal: true},
		"denied":                    {vsock: errno(syscall.EACCES), refusal: true},
		"no vsock":                  {vsock: errno(syscall.EAFNOSUPPORT), refusal: true},
		"no operation":              {vsock: errno(syscall.EINVAL), unix: errno(syscall.EINVAL), refusal: true},
		"invalid for vsock alone":   {vsock: errno(syscall.EINVAL), unix: 4},
		"out of descriptors":        {vsock: errno(syscall.EMFILE)},
		"something nobody expected": {vsock: errno(syscall.EBUSY)},
	} {
		err := ringVsock(t.Context(), gives(tc.vsock, tc.unix))
		if (err == nil) != tc.reached || (err != nil && vsockRefusal(err) != tc.refusal) {
			t.Errorf("%s: %v", name, err)
		}
	}
	failing := func(context.Context, int) (int32, error) { return 0, errRing }
	if err := ringVsock(t.Context(), failing); !errors.Is(err, errRing) || vsockRefusal(err) {
		t.Errorf("%v", err)
	}
	for e, refusal := range map[syscall.Errno]bool{
		syscall.EPERM: true, syscall.EACCES: true, syscall.ENOSYS: true,
		syscall.ENOMEM: false, syscall.EINVAL: false, syscall.EMFILE: false,
	} {
		if err := setupError(e); vsockRefusal(err) != refusal {
			t.Errorf("setup: %v", err)
		}
	}
}

// io_uring is one of the ways of a VsockAny target.
func TestSystemTriesRing(t *testing.T) {
	t.Parallel()

	var names []string
	for _, e := range system().entries {
		names = append(names, e.name)
	}
	if !slices.Contains(names, "io_uring") {
		t.Error(names)
	}
}
