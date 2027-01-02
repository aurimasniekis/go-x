package probe

import (
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	arpHeader = "IP address       HW type     Flags       HW address            Mask     Device\n"
	routeHead = "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\n"
)

func arpLine(ip, flags, device string) string {
	return ip + "  0x1  " + flags + "  02:00:00:00:00:01  *  " + device + "\n"
}

// fakeBound is a socket that does what a test says.
type fakeBound struct {
	sendErr func(attempt int) error
	replies answer
	sends   int
}

func (f *fakeBound) send() error {
	f.sends++
	if f.sendErr != nil {
		return f.sendErr(f.sends)
	}
	return nil
}
func (f *fakeBound) answer() answer { return f.replies }
func (*fakeBound) close()           {}

type boundCase struct {
	name       string
	kind       Kind
	address    string
	interfaces []net.Interface
	listError  error
	arp        string
	arpError   error
	routes     string
	routeError error
	six        map[string]neighbor
	sixError   error
	open       func(v variant) error
	send       func(v variant, attempt int) error
	replies    answer
	want       Outcome
	detail     string
	found      []string
}

var oneLink = []net.Interface{
	{Index: 1, Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
	{Index: 2, Name: "eth0", Flags: net.FlagUp},
	{Index: 3, Name: "down0"},
}

func refuseAll(errno syscall.Errno) func(variant, int) error {
	return func(variant, int) error { return os.NewSyscallError("sendmsg", errno) }
}

func TestBoundJudgement(t *testing.T) {
	t.Parallel()

	complete := arpHeader + arpLine("192.0.2.1", "0x2", "eth0")
	waiting := arpHeader + arpLine("192.0.2.1", "0x0", "eth0") + arpLine("192.0.2.9", "0x2", "eth0")
	byGateway := routeHead + "eth0\t00000000\t010200C0\t0003\t0\t0\t0\t00000000\n"

	cases := []boundCase{
		{name: "resolved", arp: complete, want: Reached, detail: "resolved on eth0", found: []string{"eth0"}},
		{
			name: "resolved on another device", arp: arpHeader + arpLine("192.0.2.1", "0x2", "lo"),
			want: Failed, detail: "without asking",
		},
		{name: "not resolved", arp: waiting, want: TimedOut, detail: "not resolved on eth0"},
		{name: "nothing asked", arp: arpHeader, want: Failed, detail: "without asking"},
		{name: "by a gateway", arp: waiting, routes: byGateway, want: Failed, detail: "by a gateway"},
		{name: "resolved although a gateway", arp: complete, routes: byGateway, want: Reached},
		{name: "routes unreadable", arp: waiting, routeError: fs.ErrPermission, want: Failed, detail: "read routes"},
		{name: "neighbors unreadable", arpError: fs.ErrPermission, want: Failed, detail: "read neighbors"},
		{name: "neighbors garbled", arp: "nonsense\n", want: Failed, detail: "unreadable neighbor table"},
		{
			name: "every send refused", arp: complete, send: refuseAll(syscall.ENETUNREACH),
			want: Blocked, detail: "network is unreachable",
		},
		{
			name: "every option refused", arp: complete,
			open: func(variant) error { return os.NewSyscallError("setsockopt", syscall.EPERM) },
			want: Blocked, detail: "operation not permitted",
		},
		{
			name: "every option unknown", arp: complete,
			open: func(variant) error { return os.NewSyscallError("setsockopt", syscall.ENOPROTOOPT) },
			want: Blocked,
		},
		{
			name: "no descriptors", arp: waiting,
			open: func(variant) error { return os.NewSyscallError("socket", syscall.EMFILE) },
			want: Failed, detail: "too many open files",
		},
		{
			name: "one way fails for lack of buffers", arp: waiting,
			send: func(v variant, _ int) error {
				if v.how == bindIndex {
					return syscall.ENOBUFS
				}
				return nil
			}, want: Failed, detail: "no buffer space",
		},
		{
			name: "resolved although one way failed", arp: complete,
			send: func(v variant, _ int) error {
				if v.how == bindIndex {
					return syscall.ENOBUFS
				}
				return nil
			}, want: Reached,
		},
		{
			name: "a way that closes after the first send", arp: waiting,
			send: func(_ variant, attempt int) error {
				if attempt > 1 {
					return syscall.EHOSTUNREACH
				}
				return nil
			}, want: TimedOut,
		},
		{
			name: "connected", kind: BoundTCP, arp: arpHeader, replies: connected,
			want: Reached, detail: "connection was established",
		},
		{
			name: "refused by a gateway's side", kind: BoundTCP, arp: arpHeader, replies: rejected,
			want: Refused, detail: "refused",
		},
		{name: "refused and resolved", kind: BoundTCP, arp: complete, replies: rejected, want: Reached},
		{
			name: "no interfaces", interfaces: []net.Interface{oneLink[0], oneLink[2]},
			want: Blocked, detail: "no interface",
		},
		{name: "interfaces unreadable", listError: fs.ErrPermission, want: Failed, detail: "list interfaces"},
		{name: "4 in 6", address: "[::ffff:192.0.2.1]:53", arp: complete, want: Reached},
		{name: "ipv6 resolved", address: "[2001:db8::1]:53", six: map[string]neighbor{"eth0": resolved}, want: Reached},
		{name: "ipv6 not resolved", address: "[2001:db8::1]:53", six: map[string]neighbor{"eth0": asked}, want: TimedOut},
		{name: "ipv6 table unreadable", address: "[fe80::1]:53", sixError: errNeighbours, want: Failed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func (tc boundCase) run(t *testing.T) {
	t.Helper()
	if tc.kind == "" {
		tc.kind = BoundUDP
	}
	if tc.address == "" {
		tc.address = "192.0.2.1:53"
	}
	if tc.interfaces == nil {
		tc.interfaces = oneLink
	}
	if tc.routes == "" {
		tc.routes = routeHead
	}
	var mu sync.Mutex
	var opened []link
	p := prober{
		interfaces: func() ([]net.Interface, error) { return tc.interfaces, tc.listError },
		readFile: func(name string) ([]byte, error) {
			switch name {
			case arpFile:
				return []byte(tc.arp), tc.arpError
			case routeFile4:
				return []byte(tc.routes), tc.routeError
			case routeFile6:
				return nil, tc.routeError
			}
			return nil, fs.ErrNotExist
		},
		neighbors6: func(netip.Addr, []link) (map[string]neighbor, error) { return tc.six, tc.sixError },
		open: func(_ bool, l link, v variant, _ netip.AddrPort) (boundSocket, error) {
			mu.Lock()
			defer mu.Unlock()
			opened = append(opened, l)
			if tc.open != nil {
				if err := tc.open(v); err != nil {
					return nil, err
				}
			}
			f := &fakeBound{replies: tc.replies}
			if tc.send != nil {
				f.sendErr = func(attempt int) error { return tc.send(v, attempt) }
			}
			return f, nil
		},
	}
	o := p.attempt(t.Context(), Target{Name: "x", Kind: tc.kind, Address: tc.address}, 30*time.Millisecond, prior{})
	if o.Outcome != tc.want || !strings.Contains(o.Detail, tc.detail) {
		t.Errorf("%s %q, want %s with %q", o.Outcome, o.Detail, tc.want, tc.detail)
	}
	if tc.found != nil && !slices.Equal(o.Found, tc.found) {
		t.Errorf("found %v, want %v", o.Found, tc.found)
	}
	for _, l := range opened {
		if l.name != "eth0" {
			t.Errorf("tried %s", l.name)
		}
	}
}

func TestBoundCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	p := prober{
		interfaces: func() ([]net.Interface, error) { return oneLink, nil },
		readFile: func(string) ([]byte, error) {
			cancel()
			return []byte(arpHeader), nil
		},
		open: func(bool, link, variant, netip.AddrPort) (boundSocket, error) { return &fakeBound{}, nil },
	}
	var o Observation
	p.bound(ctx, Target{Kind: BoundUDP, Address: "192.0.2.1:53"}, time.Minute, prior{}, &o)
	if o.Outcome != Failed || !strings.Contains(o.Detail, "canceled") {
		t.Errorf("%s %q", o.Outcome, o.Detail)
	}
}

func TestVariants(t *testing.T) {
	t.Parallel()

	has := func(all []variant, how binding) bool {
		return slices.ContainsFunc(all, func(v variant) bool { return v.how == how })
	}
	four, local := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("fe80::1")
	if all := variants(false, four); !has(all, bindPktinfo) || has(all, bindZone) {
		t.Errorf("udp: %v", all)
	}
	if all := variants(true, local); has(all, bindPktinfo) || !has(all, bindZone) {
		t.Errorf("tcp link-local: %v", all)
	}
}

func TestParseARP(t *testing.T) {
	t.Parallel()

	addr := netip.MustParseAddr("192.0.2.1")
	table := arpHeader + arpLine("192.0.2.1", "0x0", "eth0") + arpLine("192.0.2.1", "0x6", "eth1") +
		arpLine("192.0.2.2", "0x2", "eth2")
	got, err := parseARP(table, addr)
	if err != nil || len(got) != 2 || got["eth0"] != asked || got["eth1"] != resolved {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{
		"", "IP address\nshort\n", arpHeader + arpLine("nonsense", "0x2", "e"),
		arpHeader + arpLine("192.0.2.1", "zz", "e"),
	} {
		if _, err := parseARP(bad, addr); !errors.Is(err, errNeighbours) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// message builds the data of a netlink neighbor message.
func message(index uint32, state uint16, addr netip.Addr) []byte {
	b := make([]byte, ndmsgLen, 64)
	binary.NativeEndian.PutUint32(b[4:], index)
	binary.NativeEndian.PutUint16(b[8:], state)
	raw := addr.AsSlice()
	b = binary.NativeEndian.AppendUint16(b, uint16(4+len(raw)))
	b = binary.NativeEndian.AppendUint16(b, ndaDst)
	return append(b, raw...)
}

func TestNeighborEntry(t *testing.T) {
	t.Parallel()

	addr := netip.MustParseAddr("2001:db8::1")
	for state, want := range map[uint16]neighbor{
		nudIncomplete: asked, nudFailed: asked, nudReachable: resolved, nudStale: resolved,
		nudDelay: resolved, nudProbe: resolved, nudPermanent: resolved,
		0x40: unlisted, // NUD_NOARP: the interface resolves nothing
		0:    unlisted,
	} {
		index, ip, got, err := neighborEntry(message(7, state, addr))
		if err != nil || index != 7 || ip != addr || got != want {
			t.Errorf("state %#x: %d %s %d %v", state, index, ip, got, err)
		}
	}
	bad := message(1, nudStale, addr)
	badLength := slices.Clone(bad)
	binary.NativeEndian.PutUint16(badLength[ndmsgLen:], 2)
	badAddress := slices.Clone(bad[:ndmsgLen+4+3])
	binary.NativeEndian.PutUint16(badAddress[ndmsgLen:], 7)
	for _, data := range [][]byte{nil, badLength, badAddress} {
		if _, _, _, err := neighborEntry(data); !errors.Is(err, errNeighbours) {
			t.Errorf("%x: %v", data, err)
		}
	}
}

func FuzzParseARP(f *testing.F) {
	f.Add(arpHeader + arpLine("192.0.2.1", "0x2", "eth0"))
	f.Add("IP address\nx\n")
	f.Fuzz(func(t *testing.T, table string) {
		found, err := parseARP(table, netip.MustParseAddr("192.0.2.1"))
		if err != nil && found != nil {
			t.Error("entries with an error")
		}
	})
}

func FuzzNeighborEntry(f *testing.F) {
	f.Add(message(1, nudStale, netip.MustParseAddr("2001:db8::1")))
	f.Add([]byte{1, 2, 3})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, addr, state, err := neighborEntry(data)
		if err != nil && (addr.IsValid() || state != unlisted) {
			t.Error("a result with an error")
		}
	})
}

func BenchmarkParseARP(b *testing.B) {
	table := arpHeader + strings.Repeat(arpLine("192.0.2.2", "0x2", "eth0"), 100)
	addr := netip.MustParseAddr("192.0.2.1")
	for b.Loop() {
		if _, err := parseARP(table, addr); err != nil {
			b.Fatal(err)
		}
	}
}

func TestVsockAnyJudgement(t *testing.T) {
	t.Parallel()

	gives := func(err error) vsockEntry {
		return vsockEntry{name: "entry", try: func(context.Context) error { return err }}
	}
	errno := func(e syscall.Errno) vsockEntry { return gives(os.NewSyscallError("socket", e)) }
	for name, tc := range map[string]struct {
		entries []vsockEntry
		want    Outcome
	}{
		"one way open":          {[]vsockEntry{errno(syscall.EPERM), gives(nil)}, Reached},
		"open beside a failure": {[]vsockEntry{gives(errors.New("crash")), gives(nil)}, Reached},
		"every way refused": {[]vsockEntry{
			errno(syscall.EPERM), errno(syscall.ENOSYS), errno(syscall.EAFNOSUPPORT), errno(syscall.EINVAL),
			gives(errSeccompKill), gives(errNoEntry),
		}, Blocked},
		"a crash":        {[]vsockEntry{errno(syscall.EPERM), gives(errors.New("crash"))}, Failed},
		"no descriptors": {[]vsockEntry{errno(syscall.EMFILE)}, Failed},
		"no memory":      {[]vsockEntry{errno(syscall.ENOMEM)}, Failed},
		"try again":      {[]vsockEntry{errno(syscall.EAGAIN)}, Failed},
		"no operation":   {[]vsockEntry{gives(errNoOperation)}, Blocked},
	} {
		p := prober{entries: tc.entries}
		o := p.attempt(t.Context(), Target{Name: "x", Kind: VsockAny}, time.Second, prior{})
		if o.Outcome != tc.want || o.Detail == "" {
			t.Errorf("%s: %s %q, want %s", name, o.Outcome, o.Detail, tc.want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	p := prober{entries: []vsockEntry{{name: "x", try: func(context.Context) error {
		cancel()
		return nil
	}}}}
	if o := p.attempt(ctx, Target{Name: "x", Kind: VsockAny}, time.Second, prior{}); o.Outcome != Failed {
		t.Errorf("canceled: %s", o.Outcome)
	}
}
