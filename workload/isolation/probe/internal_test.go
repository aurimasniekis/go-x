package probe

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// The judgement of every outcome, with and without a working control.
func TestJudge(t *testing.T) {
	t.Parallel()

	target := Target{Name: "x", Kind: TCP, Address: "192.0.2.1:80"}
	other := target
	other.Address = "192.0.2.2:80"
	control := func(t Target, outcome Outcome) Observation {
		return Observation{Target: t, Outcome: outcome, TimeoutMillis: 2000}
	}
	good := []Observation{control(target, Reached)}
	changed := func(change func(*Target)) Target {
		c := target
		change(&c)
		return c
	}
	bad := map[string][]Observation{
		"none":                nil,
		"blocked":             {control(target, Blocked)},
		"timed out":           {control(target, TimedOut)},
		"failed":              {control(target, Failed)},
		"of another place":    {control(other, Reached)},
		"of another name":     {control(changed(func(t *Target) { t.Name = "y" }), Reached)},
		"of another kind":     {control(changed(func(t *Target) { t.Kind = UDP }), Reached)},
		"of another query":    {control(changed(func(t *Target) { t.Query = "example.com" }), Reached)},
		"of other exceptions": {control(changed(func(t *Target) { t.Except = []string{"eth0"} }), Reached)},
		"of another payload":  {control(changed(func(t *Target) { t.Payload = []byte("a") }), Reached)},
		"of another expect":   {control(changed(func(t *Target) { t.Expect = []byte("a") }), Reached)},
		"given more time":     {{Target: target, Outcome: Reached, TimeoutMillis: 2001}},
		"without a time":      {{Target: target, Outcome: Reached}},
		"refused":             {control(target, Refused)},
		"one of two":          {control(target, Reached), control(target, Blocked)},
	}

	for _, outcome := range []Outcome{Reached, Blocked, Refused, TimedOut, Mismatched, Failed, ""} {
		o := Observation{Target: target, Outcome: outcome, TimeoutMillis: 2000}
		prohibited := map[Outcome]isolation.Level{Reached: isolation.Missing, Blocked: isolation.Enforced, TimedOut: isolation.Enforced}
		required := map[Outcome]isolation.Level{Reached: isolation.Enforced, Blocked: isolation.Missing, Refused: isolation.Missing, TimedOut: isolation.Missing, Mismatched: isolation.Missing}
		want := func(m map[Outcome]isolation.Level) isolation.Level {
			if l, ok := m[outcome]; ok {
				return l
			}
			return isolation.Unknown
		}
		if got, _ := judge(&o, false, good); got != want(prohibited) {
			t.Errorf("prohibited %q = %s, want %s", outcome, got, want(prohibited))
		}
		if got, _ := judge(&o, true, nil); got != want(required) {
			t.Errorf("required %q = %s, want %s", outcome, got, want(required))
		}
		for name, c := range bad {
			if got, reason := judge(&o, false, c); got != isolation.Unknown || reason == "" {
				t.Errorf("prohibited %q, control %s = %s, want unknown", outcome, name, got)
			}
		}
	}
}

func TestOutputJudge(t *testing.T) {
	t.Parallel()

	target := Target{Name: "x", Kind: Packet}
	seen := Observation{Target: target, Outcome: Reached, TimeoutMillis: 2000}
	gone := Observation{Target: target, Outcome: Refused, TimeoutMillis: 2000}
	first := Output{Results: []Result{{Target: target, Outcome: Blocked, TimeoutMillis: 2000}}}

	if got := first.Judge([]Observation{seen, seen}).Results[0].Level; got != isolation.Enforced {
		t.Errorf("both controls reached: %s", got)
	}
	if got := first.Judge([]Observation{seen, gone}).Results[0].Level; got != isolation.Unknown {
		t.Errorf("the control after did not reach: %s", got)
	}
	if first.Results[0].Level != "" {
		t.Error("Judge changed its receiver")
	}
}

type timeout struct{}

func (timeout) Error() string   { return "timeout" }
func (timeout) Timeout() bool   { return true }
func (timeout) Temporary() bool { return true }

func TestClassify(t *testing.T) {
	t.Parallel()

	wrap := func(errno syscall.Errno) error {
		return &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", errno)}
	}
	tests := []struct {
		err  error
		want Outcome
	}{
		{wrap(syscall.ECONNREFUSED), Refused},
		{wrap(syscall.ENETUNREACH), Blocked},
		{wrap(syscall.EHOSTUNREACH), Blocked},
		{wrap(syscall.EPERM), Blocked},
		{wrap(syscall.EACCES), Blocked},
		{wrap(syscall.EAFNOSUPPORT), Blocked},
		{wrap(syscall.EMFILE), Failed},
		{wrap(syscall.ENOBUFS), Failed},
		{wrap(syscall.EADDRNOTAVAIL), Failed},
		{errors.New("something else"), Failed},
		{wrap(syscall.ETIMEDOUT), TimedOut},
		{context.DeadlineExceeded, TimedOut},
		{os.ErrDeadlineExceeded, TimedOut},
		{timeout{}, TimedOut},
	}
	for _, tc := range tests {
		if got := classify(t.Context(), tc.err); got != tc.want {
			t.Errorf("classify(%v) = %s, want %s", tc.err, got, tc.want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := classify(ctx, wrap(syscall.ECONNREFUSED)); got != Failed {
		t.Errorf("after the caller gave up: %s", got)
	}
}

// past is a context whose deadline has passed and that does not say so yet.
type past struct{ context.Context } //nolint:containedctx // a context with a made-up deadline

func (past) Deadline() (time.Time, bool) { return time.Unix(1, 0), true }

func TestClassifyAtTheCallersDeadline(t *testing.T) {
	t.Parallel()

	if got := classify(past{t.Context()}, context.DeadlineExceeded); got != Failed {
		t.Errorf("classify = %s, want an error", got)
	}
}

// word is a value of /proc/net/route for the four bytes, on this machine.
func word(a, b, c, d byte) string {
	return fmt.Sprintf("%08X", binary.NativeEndian.Uint32([]byte{a, b, c, d}))
}

func table4() string {
	line := func(iface, dest, flags, mask string) string {
		return iface + "\t" + dest + "\t00000000\t" + flags + "\t0\t0\t0\t" + mask + "\t0\t0\t0\n"
	}
	return "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		line("eth0", word(172, 18, 0, 0), "0001", word(255, 255, 0, 0)) +
		line("eth1", word(10, 0, 0, 0), "0000", word(255, 0, 0, 0)) +
		line("eth2", word(192, 0, 2, 0), "0201", word(255, 255, 255, 0)) +
		line("lo", word(127, 0, 0, 0), "0001", word(255, 0, 0, 0))
}

const table6 = "fe800000000000000000000000000000 40 00000000000000000000000000000000 00 " +
	"00000000000000000000000000000000 00000100 00000001 00000000 00000001 eth0\n" +
	"00000000000000000000000000000000 00 00000000000000000000000000000000 00 " +
	"00000000000000000000000000000000 ffffffff 00000001 00000000 00200200 lo\n" +
	"00000000000000000000000000000001 80 00000000000000000000000000000000 00 " +
	"00000000000000000000000000000000 00000000 00000002 00000000 80200001 lo\n"

// fake is a prober that touches nothing.
func fake(files map[string]string) prober {
	return prober{
		dial: func(context.Context, string, string) (net.Conn, error) { return nil, syscall.ENETUNREACH },
		socket: func(kind Kind, ipv6 bool) error {
			switch {
			case kind == Vsock:
				return nil
			case ipv6:
				return syscall.EAFNOSUPPORT
			case kind == Packet:
				return syscall.EPERM
			default:
				return errors.New("not here")
			}
		},
		readFile: func(name string) ([]byte, error) {
			if data, ok := files[name]; ok {
				return []byte(data), nil
			}
			return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EACCES}
		},
		interfaces: func() ([]net.Interface, error) {
			return []net.Interface{
				{Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
				{Name: "eth0", Flags: net.FlagUp},
				{Name: "eth1", Flags: net.FlagUp},
				{Name: "tunl0"},
			}, nil
		},
	}
}

func TestLocalChecks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		target Target
		want   Outcome
		found  []string
	}{
		{name: "vsock", target: Target{Kind: Vsock}, want: Reached},
		{name: "raw ipv6", target: Target{Kind: Raw, Address: "ipv6"}, want: Blocked},
		{name: "raw ipv4 cannot run", target: Target{Kind: Raw, Address: "ipv4"}, want: Failed},
		{name: "packet", target: Target{Kind: Packet}, want: Blocked},
		{name: "tcp without a route", target: Target{Kind: TCP, Address: "192.0.2.1:80"}, want: Blocked},
		{name: "route in the subnet", target: Target{Kind: Route, Address: "172.18.3.4"}, want: Reached, found: []string{"172.18.0.0/16 on eth0"}},
		{name: "mapped address", target: Target{Kind: Route, Address: "::ffff:172.18.3.4"}, want: Reached, found: []string{"172.18.0.0/16 on eth0"}},
		{name: "loopback route", target: Target{Kind: Route, Address: "127.0.0.1"}, want: Blocked},
		{name: "ipv6 loopback route", target: Target{Kind: Route, Address: "::1"}, want: Blocked},
		{name: "route that is down", target: Target{Kind: Route, Address: "10.1.2.3"}, want: Blocked},
		{name: "reject route", target: Target{Kind: Route, Address: "192.0.2.1"}, want: Blocked},
		{name: "link local", target: Target{Kind: Route, Address: "fe80::1"}, want: Reached, found: []string{"fe80::/64 on eth0"}},
		{name: "no ipv6 route out", target: Target{Kind: Route, Address: "2001:db8::1"}, want: Blocked},
		{name: "any interface", target: Target{Kind: Interface, Address: "*"}, want: Reached, found: []string{"eth0", "eth1"}},
		{name: "another interface", target: Target{Kind: Interface, Address: "*", Except: []string{"eth0"}}, want: Reached, found: []string{"eth1"}},
		{name: "no other", target: Target{Kind: Interface, Address: "*", Except: []string{"eth0", "eth1"}}, want: Blocked},
		{name: "down", target: Target{Kind: Interface, Address: "tunl0"}, want: Blocked},
	}
	p := fake(map[string]string{routeFile4: table4(), routeFile6: table6})
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.target.Name = "x"
			out, err := p.run(t.Context(), Input{Required: []Target{tc.target}})
			if err != nil {
				t.Fatal(err)
			}
			got := out.Results[0]
			if got.Outcome != tc.want || !slices.Equal(got.Found, tc.found) {
				t.Errorf("got %s %v (%s), want %s %v", got.Outcome, got.Found, got.Detail, tc.want, tc.found)
			}
		})
	}
}

// A listing that cannot be read is unknown, never blocked.
func TestListingFails(t *testing.T) {
	t.Parallel()

	p := fake(map[string]string{routeFile4: "what is this\n"})
	p.interfaces = func() ([]net.Interface, error) { return nil, syscall.EPERM }
	out, err := p.run(t.Context(), Input{Required: []Target{
		{Name: "unreadable", Kind: Route, Address: "2001:db8::1"},
		{Name: "garbled", Kind: Route, Address: "192.0.2.1"},
		{Name: "interfaces", Kind: Interface, Address: "*"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range out.Results {
		if r.Outcome != Failed || r.Level != isolation.Unknown {
			t.Errorf("%s: %s %s, want an unknown error", r.Target.Name, r.Outcome, r.Level)
		}
	}
}

func TestParseRoutesErrors(t *testing.T) {
	t.Parallel()

	for _, bad := range []string{"", "Iface\nshort\n", "Iface\neth0 x 0 0 0 0 0 0\n"} {
		if _, err := parseRoutes4(bad); !errors.Is(err, errRouteTable) {
			t.Errorf("parseRoutes4(%q) = %v", bad, err)
		}
	}
	line := func(dest, length, flags string) string {
		return dest + " " + length + " 0 0 0 0 0 0 " + flags + " eth0\n"
	}
	for _, bad := range []string{
		"short\n", line("zz", "00", "00000001"), line("00", "00", "00000001"),
		line("00000000000000000000000000000000", "ff", "00000001"),
		line("00000000000000000000000000000000", "00", "x"),
	} {
		if _, err := parseRoutes6(bad); !errors.Is(err, errRouteTable) {
			t.Errorf("parseRoutes6(%q) = %v", bad, err)
		}
	}
}

// The system's own socket calls give one of the outcomes the kernel can give.
func TestSystemSockets(t *testing.T) {
	t.Parallel()

	out, err := Run(t.Context(), Input{Required: []Target{
		{Name: "raw4", Kind: Raw, Address: "ipv4"},
		{Name: "raw6", Kind: Raw, Address: "ipv6"},
		{Name: "packet", Kind: Packet},
		{Name: "vsock", Kind: Vsock},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range out.Results {
		t.Logf("%s: %s %s", r.Target.Name, r.Outcome, r.Detail)
		if r.Outcome == TimedOut {
			t.Errorf("%s timed out", r.Target.Name)
		}
	}
}

func FuzzParseRoutes(f *testing.F) {
	f.Add(table4())
	f.Add(table6)
	f.Fuzz(func(_ *testing.T, data string) {
		_, _ = parseRoutes4(data)
		_, _ = parseRoutes6(data)
	})
}

func BenchmarkParseRoutes(b *testing.B) {
	table := table4()
	for b.Loop() {
		if _, err := parseRoutes4(table); err != nil {
			b.Fatal(err)
		}
	}
}
