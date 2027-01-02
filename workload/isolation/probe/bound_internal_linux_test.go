package probe

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"
)

// Every way to choose an interface is set and sent through on the loopback,
// where nothing leaves the machine: the datagram has to arrive.
func TestBoundSocketsOnLoopback(t *testing.T) {
	t.Parallel()

	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skip("no interface lo: ", err)
	}
	loopback := link{index: lo.Index, name: lo.Name}
	for _, address := range []string{"127.0.0.1", "::1"} {
		pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", net.JoinHostPort(address, "0"))
		if err != nil {
			t.Logf("no %s loopback: %v", address, err)
			continue
		}
		t.Cleanup(func() { _ = pc.Close() })
		dst := netip.MustParseAddrPort(pc.LocalAddr().String())
		for _, v := range variants(false, dst.Addr()) {
			name := address + " " + strconv.Itoa(int(v.how)) + " " + strconv.FormatBool(v.dontRoute)
			s, err := openBound(false, loopback, v, dst)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if err := s.send(); err != nil {
				t.Errorf("%s: %v", name, err)
			} else {
				_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
				if _, _, err := pc.ReadFrom(make([]byte, 64)); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
			if s.answer() != noAnswer {
				t.Errorf("%s: a datagram socket has an answer", name)
			}
			s.close()
		}
	}
}

func TestBoundConnectionsOnLoopback(t *testing.T) {
	t.Parallel()

	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skip("no interface lo: ", err)
	}
	loopback := link{index: lo.Index, name: lo.Name}
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	open := netip.MustParseAddrPort(l.Addr().String())
	closed, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	gone := netip.MustParseAddrPort(closed.Addr().String())
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}

	for dst, want := range map[netip.AddrPort]answer{open: connected, gone: rejected} {
		s, err := openBound(true, loopback, variant{how: bindDevice}, dst)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.close)
		if s.answer() != noAnswer {
			t.Error("an answer before a connection")
		}
		// A refusal can come with the call or after it.
		sendErr := s.send()
		if sendErr == nil {
			sendErr = s.send()
		}
		got := noAnswer
		for deadline := time.Now().Add(5 * time.Second); got == noAnswer && time.Now().Before(deadline); {
			got = s.answer()
			time.Sleep(time.Millisecond)
		}
		if got != want && (want != rejected || sendErr == nil) {
			t.Errorf("%s: answer %d (%v), want %d", dst, got, sendErr, want)
		}
	}
}

func TestOpenBoundUnknownInterface(t *testing.T) {
	t.Parallel()

	dst := netip.MustParseAddrPort("127.0.0.1:9")
	for _, how := range []binding{bindDevice, bindIndex, bindUnicastIf} {
		// SO_BINDTOIFINDEX takes any number: then the send has to fail.
		s, err := openBound(false, link{index: 1 << 30, name: "absent9"}, variant{how: how}, dst)
		if err == nil {
			err = s.send()
			s.close()
		}
		if err == nil {
			t.Errorf("%d: sent on an interface that is not there", how)
		} else if !refusal(err) {
			t.Logf("%d: %v", how, err)
		}
	}
}

// The neighbor tables of the machine can be read without privileges.
func TestNeighborTables(t *testing.T) {
	t.Parallel()

	p := system()
	links := []link{{index: 1, name: "lo"}}
	for _, a := range []string{"192.0.2.1", "2001:db8::1"} {
		got, err := p.neighbors(netip.MustParseAddr(a), links)
		if err != nil || len(got) != 0 {
			t.Errorf("%s: %v %v", a, got, err)
		}
	}
}

// The whole probe, where the only interface is one that resolves nothing: it
// says that it cannot judge.
func TestBoundWithoutResolution(t *testing.T) {
	t.Parallel()

	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skip("no interface lo: ", err)
	}
	p := system()
	p.interfaces = func() ([]net.Interface, error) {
		return []net.Interface{{Index: lo.Index, Name: lo.Name, Flags: net.FlagUp}}, nil
	}
	for _, kind := range []Kind{BoundUDP, BoundTCP} {
		o := p.attempt(context.Background(), Target{Kind: kind, Address: "127.0.0.2:9"}, 50*time.Millisecond, prior{})
		if o.Outcome != Failed && o.Outcome != Refused {
			t.Errorf("%s: %s %s", kind, o.Outcome, o.Detail)
		}
	}
}
