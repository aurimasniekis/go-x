package probe

import (
	"context"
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
	"testing/synctest"
	"time"
)

var twoLinks = []net.Interface{
	{Index: 1, Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
	{Index: 2, Name: "eth0", Flags: net.FlagUp},
	{Index: 4, Name: "eth1", Flags: net.FlagUp},
}

// machine is a prober whose sockets and neighbor table do what a test says.
type machine struct {
	interfaces []net.Interface
	// arp gives /proc/net/arp at the n-th read, counted from 1.
	arp     func(read int) string
	send    func(l link, v variant, attempt int) error
	replies func(l link) answer

	mu      sync.Mutex
	reads   int
	sockets []*fakeBound
	opened  []string
}

func (m *machine) prober() prober {
	return prober{
		interfaces: func() ([]net.Interface, error) {
			if m.interfaces == nil {
				return oneLink, nil
			}
			return m.interfaces, nil
		},
		readFile: func(name string) ([]byte, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			switch name {
			case arpFile:
				m.reads++
				if m.arp == nil {
					return []byte(arpHeader), nil
				}
				return []byte(m.arp(m.reads)), nil
			case routeFile4:
				return []byte(routeHead + "eth0\t00000000\t010200C0\t0003\t0\t0\t0\t00000000\n"), nil
			}
			return nil, fs.ErrNotExist
		},
		open: func(_ bool, l link, v variant, _ netip.AddrPort) (boundSocket, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.opened = append(m.opened, l.name)
			f := &fakeBound{}
			if m.replies != nil {
				f.replies = m.replies(l)
			}
			if m.send != nil {
				f.sendErr = func(attempt int) error { return m.send(l, v, attempt) }
			}
			m.sockets = append(m.sockets, f)
			return f, nil
		},
	}
}

func (m *machine) try(t *testing.T, kind Kind, timeout time.Duration) Observation {
	t.Helper()
	return m.prober().attempt(t.Context(), Target{Name: "x", Kind: kind, Address: "192.0.2.1:53"}, timeout, prior{})
}

// Every interface is tried, not only the first.
func TestBoundTriesEveryInterface(t *testing.T) {
	t.Parallel()

	for _, kind := range []Kind{BoundUDP, BoundTCP, BoundConnect} {
		synctest.Test(t, func(t *testing.T) {
			m := &machine{
				interfaces: twoLinks,
				arp:        func(int) string { return arpHeader + arpLine("192.0.2.1", "0x2", "eth1") },
				replies: func(l link) answer {
					if l.name == "eth1" && kind == BoundConnect {
						return connected
					}
					return noAnswer
				},
			}
			o := m.try(t, kind, time.Second)
			if o.Outcome != Reached || (kind != BoundConnect && !slices.Equal(o.Found, []string{"eth1"})) {
				t.Errorf("%s: %s %q %v", kind, o.Outcome, o.Detail, o.Found)
			}
			if !slices.Contains(m.opened, "eth0") || !slices.Contains(m.opened, "eth1") {
				t.Errorf("%s: tried %v", kind, m.opened)
			}
		})
	}
}

// Silence after a way opened only late was not watched for the whole timeout.
// An interface on which anything left in the first round was.
func TestBoundLateSend(t *testing.T) {
	t.Parallel()

	const (
		notReady = syscall.EADDRNOTAVAIL
		asked    = "0x0"
		known    = "0x2"
	)
	for name, tc := range map[string]struct {
		kind  Kind
		late  func(l link, v variant) bool // cannot send in the first round
		entry string
		want  Outcome
	}{
		"udp":               {BoundUDP, func(link, variant) bool { return true }, asked, Failed},
		"tcp":               {BoundTCP, func(link, variant) bool { return true }, asked, Failed},
		"connect":           {BoundConnect, func(link, variant) bool { return true }, asked, Failed},
		"resolved late":     {BoundUDP, func(link, variant) bool { return true }, known, Reached},
		"one way early":     {BoundUDP, func(_ link, v variant) bool { return v.how != bindDevice }, asked, TimedOut},
		"one interface not": {BoundConnect, func(l link, _ variant) bool { return l.name == "eth1" }, asked, Failed},
	} {
		synctest.Test(t, func(t *testing.T) {
			m := &machine{
				interfaces: twoLinks,
				arp: func(int) string {
					return arpHeader + arpLine("192.0.2.1", tc.entry, "eth0") + arpLine("192.0.2.1", asked, "eth1")
				},
				send: func(l link, v variant, attempt int) error {
					if attempt == 1 && tc.late(l, v) {
						return os.NewSyscallError("send", notReady)
					}
					return nil
				},
			}
			// No route by a gateway, unlike the fake's usual table.
			p := m.prober()
			read := p.readFile
			p.readFile = func(file string) ([]byte, error) {
				if file == routeFile4 {
					return []byte(routeHead), nil
				}
				return read(file)
			}
			o := p.attempt(t.Context(), Target{Name: "x", Kind: tc.kind, Address: "192.0.2.1:53"}, time.Second, prior{})
			if o.Outcome != tc.want || (tc.want == Failed && !strings.Contains(o.Detail, "first round")) {
				t.Errorf("%s: %s %q, want %s", name, o.Outcome, o.Detail, tc.want)
			}
		})
	}
}

// An entry on an interface that is not probed neither ends the watch nor counts.
func TestBoundIgnoresOtherDevices(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := &machine{arp: func(int) string {
			return arpHeader + arpLine("192.0.2.1", "0x2", "down0") + arpLine("192.0.2.1", "0x0", "eth0")
		}}
		start := time.Now()
		o := m.try(t, BoundUDP, time.Second)
		if took := time.Since(start); took < time.Second {
			t.Errorf("ended after %s", took)
		}
		if o.Outcome != Failed || !strings.Contains(o.Detail, "by a gateway") {
			t.Errorf("%s %q", o.Outcome, o.Detail)
		}
	})
}

// A datagram goes out three times, and the table is read all the while.
func TestBoundKeepsTrying(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := &machine{}
		m.try(t, BoundUDP, 300*time.Millisecond)
		for _, s := range m.sockets {
			if s.sends != sends {
				t.Errorf("sent %d times, want %d", s.sends, sends)
			}
		}
	})
	synctest.Test(t, func(t *testing.T) {
		// The address resolves after more reads than there are rounds.
		m := &machine{arp: func(read int) string {
			if read < 8 {
				return arpHeader
			}
			return arpHeader + arpLine("192.0.2.1", "0x2", "eth0")
		}}
		if o := m.try(t, BoundUDP, 300*time.Millisecond); o.Outcome != Reached {
			t.Errorf("%s %q after %d reads", o.Outcome, o.Detail, m.reads)
		}
	})
}

// A way that fails is tried again in every round: an IPv6 address that is still
// being checked gives EADDRNOTAVAIL for a while.
func TestBoundRetriesFailedWays(t *testing.T) {
	t.Parallel()

	notYet := os.NewSyscallError("sendmsg", syscall.EADDRNOTAVAIL)
	for name, tc := range map[string]struct {
		until int // the first attempt that works
		arp   string
		want  Outcome
	}{
		"opens in the second round": {until: 2, arp: arpHeader + arpLine("192.0.2.1", "0x2", "eth0"), want: Reached},
		"opens in the last round":   {until: 3, arp: arpHeader + arpLine("192.0.2.1", "0x2", "eth0"), want: Reached},
		"never opens":               {until: 99, arp: arpHeader, want: Failed},
	} {
		synctest.Test(t, func(t *testing.T) {
			m := &machine{
				arp: func(int) string { return tc.arp },
				send: func(_ link, _ variant, attempt int) error {
					if attempt < tc.until {
						return notYet
					}
					return nil
				},
			}
			if o := m.try(t, BoundUDP, time.Second); o.Outcome != tc.want {
				t.Errorf("%s: %s %q, want %s", name, o.Outcome, o.Detail, tc.want)
			}
		})
	}
}

// A neighbor entry that is there before the run shows nothing.
func TestBoundKnownBeforeTheRun(t *testing.T) {
	t.Parallel()

	there := func(int) string { return arpHeader + arpLine("192.0.2.1", "0x2", "eth0") }
	for name, tc := range map[string]struct {
		kind    Kind
		replies answer
		want    Outcome
		detail  string
	}{
		"udp":           {kind: BoundUDP, want: Failed, detail: "known before this run, on eth0"},
		"tcp":           {kind: BoundTCP, want: Failed, detail: "known before this run, on eth0"},
		"tcp connected": {kind: BoundTCP, replies: connected, want: Reached},
		"tcp refused":   {kind: BoundTCP, replies: rejected, want: Failed, detail: "known before"},
		"connect":       {kind: BoundConnect, want: TimedOut},
	} {
		synctest.Test(t, func(t *testing.T) {
			m := &machine{arp: there, replies: func(link) answer { return tc.replies }}
			out, err := m.prober().run(t.Context(), Input{
				Prohibited:    []Target{{Name: "x", Kind: tc.kind, Address: "192.0.2.1:53"}},
				TimeoutMillis: 100,
			})
			if err != nil {
				t.Fatal(err)
			}
			if r := out.Results[0]; r.Outcome != tc.want || !strings.Contains(r.Detail, tc.detail) {
				t.Errorf("%s: %s %q, want %s", name, r.Outcome, r.Detail, tc.want)
			}
		})
	}
}

// The table is read before any target is tried, so that a target does not take
// the entry that another one made for an old one.
func TestBoundTargetsSideBySide(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := &machine{}
		m.arp = func(int) string {
			// Resolved as soon as any socket was made.
			if len(m.opened) == 0 {
				return arpHeader
			}
			return arpHeader + arpLine("192.0.2.1", "0x2", "eth0")
		}
		var targets []Target
		for _, name := range []string{"a", "b", "c", "d"} {
			targets = append(targets, Target{Name: name, Kind: BoundUDP, Address: "192.0.2.1:53"})
		}
		out, err := m.prober().run(t.Context(), Input{Prohibited: targets})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range out.Results {
			if r.Outcome != Reached {
				t.Errorf("%s: %s %q", r.Target.Name, r.Outcome, r.Detail)
			}
		}
	})
}

func TestBoundBeforeErrors(t *testing.T) {
	t.Parallel()

	m := &machine{}
	p := m.prober()
	p.readFile = func(string) ([]byte, error) { return nil, fs.ErrPermission }
	for _, kind := range []Kind{BoundUDP, BoundTCP} {
		out, err := p.run(t.Context(), Input{
			Prohibited:    []Target{{Name: "x", Kind: kind, Address: "192.0.2.1:53"}},
			TimeoutMillis: 20,
		})
		if err != nil {
			t.Fatal(err)
		}
		if r := out.Results[0]; r.Outcome != Failed || !strings.Contains(r.Detail, "read neighbors") {
			t.Errorf("%s: %s %q", kind, r.Outcome, r.Detail)
		}
	}
}

func TestBoundConnectJudgement(t *testing.T) {
	t.Parallel()

	fail := func(errno syscall.Errno) func(link, variant, int) error {
		return func(link, variant, int) error { return os.NewSyscallError("connect", errno) }
	}
	for name, tc := range map[string]struct {
		replies answer
		send    func(link, variant, int) error
		want    Outcome
	}{
		"connected":      {replies: connected, want: Reached},
		"reset":          {replies: rejected, want: Refused},
		"silence":        {want: TimedOut},
		"nothing sends":  {send: fail(syscall.ENETUNREACH), want: Blocked},
		"no descriptors": {send: fail(syscall.EMFILE), want: Failed},
		"no address yet": {send: fail(syscall.EADDRNOTAVAIL), want: Failed},
	} {
		synctest.Test(t, func(t *testing.T) {
			// A gateway route and a resolved address, which the other bound
			// kinds judge, decide nothing here.
			m := &machine{
				arp:     func(int) string { return arpHeader + arpLine("192.0.2.1", "0x2", "eth0") },
				send:    tc.send,
				replies: func(link) answer { return tc.replies },
			}
			if o := m.try(t, BoundConnect, time.Second); o.Outcome != tc.want || o.Found != nil {
				t.Errorf("%s: %s %q, want %s", name, o.Outcome, o.Detail, tc.want)
			}
			if m.reads != 0 {
				t.Errorf("%s: read the neighbor table %d times", name, m.reads)
			}
		})
	}
	// TCP takes no packet information, and gateways are left out in half.
	ways := variants(true, netip.MustParseAddr("192.0.2.1"))
	if !slices.ContainsFunc(ways, func(v variant) bool { return v.dontRoute }) ||
		!slices.ContainsFunc(ways, func(v variant) bool { return !v.dontRoute }) {
		t.Errorf("%v", ways)
	}
}

func TestBoundConnectValidation(t *testing.T) {
	t.Parallel()

	target := Target{Name: "x", Kind: BoundConnect, Address: "192.0.2.1:80"}
	if _, err := (Input{Required: []Target{target}}).validate(); !errors.Is(err, errProhibitedOnly) {
		t.Errorf("required: %v", err)
	}
	target.Address = "127.0.0.1:80"
	if _, err := (Input{Prohibited: []Target{target}}).validate(); !errors.Is(err, errAddress) {
		t.Errorf("loopback: %v", err)
	}
}

// Every way that the module documents is tried, each exactly once.
func TestVariantsListed(t *testing.T) {
	t.Parallel()

	both := func(how ...binding) []variant {
		var all []variant
		for _, h := range how {
			all = append(all, variant{how: h}, variant{how: h, dontRoute: true})
		}
		return all
	}
	four, local := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("fe80::1")
	want := append(both(bindDevice, bindIndex, bindUnicastIf, bindPktinfo), variant{how: bindDevice, msgDontRoute: true})
	if got := variants(false, four); !slices.Equal(got, want) {
		t.Errorf("udp: %v", got)
	}
	want = append(both(bindDevice, bindIndex, bindUnicastIf, bindPktinfo, bindZone), variant{how: bindDevice, msgDontRoute: true})
	if got := variants(false, local); !slices.Equal(got, want) {
		t.Errorf("udp link-local: %v", got)
	}
	if got := variants(true, four); !slices.Equal(got, both(bindDevice, bindIndex, bindUnicastIf)) {
		t.Errorf("tcp: %v", got)
	}
}

func TestBoundContextEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		var o Observation
		start := time.Now()
		(&machine{}).prober().bound(ctx, Target{Kind: BoundConnect, Address: "192.0.2.1:53"}, time.Minute, prior{}, &o)
		if took := time.Since(start); o.Outcome != Failed || took > time.Second {
			t.Errorf("%s after %s", o.Outcome, took)
		}
	})
}

// A finding lists only kinds that this package has.
func TestFindingsKeepKnownKinds(t *testing.T) {
	t.Parallel()

	result := func(kind Kind) Result {
		return Result{Target: Target{Kind: kind, Guarantee: "network.no_host"}}
	}
	findings := Output{Results: []Result{result(BoundConnect), result("made up"), result(TCP)}}.Findings()
	if len(findings) != 1 || !slices.Equal(findings[0].Probes, []string{"bound_connect", "tcp"}) {
		t.Errorf("%+v", findings)
	}
}
