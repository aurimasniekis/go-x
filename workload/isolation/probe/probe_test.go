package probe_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// listen opens a TCP listener on a loopback address, or skips the test.
func listen(t *testing.T, network, address string) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), network, address)
	if err != nil {
		t.Skipf("no %s loopback: %v", network, err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().String()
}

// serve answers every datagram with what reply returns; nil sends nothing.
func serve(t *testing.T, network, address string, reply func([]byte) []byte) string {
	t.Helper()
	var lc net.ListenConfig
	c, err := lc.ListenPacket(t.Context(), network, address)
	if err != nil {
		t.Skipf("no %s loopback: %v", network, err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = c.Close()
		<-done
	})
	go func() {
		defer close(done)
		buf := make([]byte, 1500)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			if answer := reply(buf[:n]); answer != nil {
				_, _ = c.WriteTo(answer, from)
			}
		}
	}()
	return c.LocalAddr().String()
}

func echo(b []byte) []byte { return b }

func silent([]byte) []byte { return nil }

// answerDNS turns a query into a response with the code NXDOMAIN.
func answerDNS(q []byte) []byte {
	a := bytes.Clone(q)
	binary.BigEndian.PutUint16(a[2:], 0x8183)
	return a
}

// closedPort returns an address of the loopback that nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	address := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func run(t *testing.T, in probe.Input) probe.Output {
	t.Helper()
	out, err := probe.Run(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A version of this package without a kind refuses the whole input and writes
// nothing, so the kind is never read as "not reachable" (0.1.1 does so for
// bound_udp, bound_tcp and vsock_any). A bound target is only prohibited, and
// only one host's address.
func TestNewKindsInput(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	unknown := `{"prohibited":[{"name":"x","kind":"bound_sctp","address":"192.0.2.1:9"}]}`
	if err := probe.Serve(t.Context(), strings.NewReader(unknown), &out); !errors.Is(err, probe.ErrInvalidInput) || out.Len() != 0 {
		t.Errorf("an unknown kind: %v, wrote %q", err, out.String())
	}
	target := probe.Target{Name: "x", Kind: probe.BoundUDP, Address: "192.0.2.1:9"}
	bad := []probe.Input{{Required: []probe.Target{target}}}
	for _, address := range []string{
		"127.0.0.1:9", "[::1]:9", "0.0.0.0:9", "224.0.0.1:9", "255.255.255.255:9", "[ff02::1]:9",
		"[fe80::1%eth0]:9", "[::ffff:127.0.0.1]:9", "192.0.2.1:0", "192.0.2.1", "example.com:9",
	} {
		target.Address = address
		bad = append(bad, probe.Input{Prohibited: []probe.Target{target}})
	}
	bad = append(bad, probe.Input{Prohibited: []probe.Target{{Name: "v", Kind: probe.VsockAny, Address: "x"}}})
	for _, in := range bad {
		if _, err := probe.Run(t.Context(), in); !errors.Is(err, probe.ErrInvalidInput) {
			t.Errorf("%+v: %v", in, err)
		}
	}
}

// A finding names the probes behind it only when one of the newer kinds is
// among them, so that what older kinds give is unchanged.
func TestFindingsProbes(t *testing.T) {
	t.Parallel()

	result := func(name string, kind probe.Kind, g isolation.Guarantee) probe.Result {
		return probe.Result{
			Target: probe.Target{Name: name, Kind: kind, Guarantee: g},
			Level:  isolation.Enforced,
		}
	}
	out := probe.Output{Results: []probe.Result{
		result("a", probe.UDP, isolation.NoHost),
		result("b", probe.BoundUDP, isolation.NoHost),
		result("c", probe.BoundUDP, isolation.NoHost),
		result("d", probe.Vsock, isolation.NoVsock),
	}}
	findings := out.Findings()
	if len(findings) != 2 || !slices.Equal(findings[0].Probes, []string{"bound_udp", "udp"}) || findings[1].Probes != nil {
		t.Errorf("%+v", findings)
	}
}

func TestRunNetwork(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		target func(t *testing.T) probe.Target
		want   probe.Outcome
	}{
		{name: "tcp4", want: probe.Reached, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.TCP, Address: listen(t, "tcp4", "127.0.0.1:0")}
		}},
		{name: "tcp6", want: probe.Reached, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.TCP, Address: listen(t, "tcp6", "[::1]:0")}
		}},
		{name: "tcp refused", want: probe.Refused, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.TCP, Address: closedPort(t)}
		}},
		{name: "udp4", want: probe.Reached, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.UDP, Address: serve(t, "udp4", "127.0.0.1:0", echo)}
		}},
		{name: "udp6", want: probe.Reached, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.UDP, Address: serve(t, "udp6", "[::1]:0", echo)}
		}},
		{name: "udp without an answer", want: probe.TimedOut, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.UDP, Address: serve(t, "udp4", "127.0.0.1:0", silent)}
		}},
		{name: "dns4", want: probe.Reached, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.DNS, Address: serve(t, "udp4", "127.0.0.1:0", answerDNS), Query: "example.com."}
		}},
		{name: "dns6", want: probe.Reached, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.DNS, Address: serve(t, "udp6", "[::1]:0", answerDNS)}
		}},
		{name: "dns echo is a mismatch", want: probe.Mismatched, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.DNS, Address: serve(t, "udp4", "127.0.0.1:0", echo)}
		}},
		{name: "udp second datagram", want: probe.Reached, target: func(t *testing.T) probe.Target {
			t.Helper()
			seen := 0 // only the goroutine of serve reads and writes it
			return probe.Target{Kind: probe.UDP, Address: serve(t, "udp4", "127.0.0.1:0", func(b []byte) []byte {
				if seen++; seen < 2 {
					return nil
				}
				return b
			})}
		}},
		{name: "dns right answer after a wrong one", want: probe.Reached, target: func(t *testing.T) probe.Target {
			t.Helper()
			seen := 0 // only the goroutine of serve reads and writes it
			return probe.Target{Kind: probe.DNS, Address: serve(t, "udp4", "127.0.0.1:0", func(q []byte) []byte {
				a := answerDNS(q)
				if seen++; seen < 2 {
					a[0] ^= 0xff
				}
				return a
			})}
		}},
		{name: "dns another id", want: probe.Mismatched, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.DNS, Address: serve(t, "udp4", "127.0.0.1:0", func(q []byte) []byte {
				a := answerDNS(q)
				a[0] ^= 0xff
				return a
			})}
		}},
		{name: "dns short answer", want: probe.Mismatched, target: func(t *testing.T) probe.Target {
			t.Helper()
			return probe.Target{Kind: probe.DNS, Address: serve(t, "udp4", "127.0.0.1:0", func(q []byte) []byte {
				return answerDNS(q)[:11]
			})}
		}},
		{name: "no such interface", want: probe.Blocked, target: func(*testing.T) probe.Target {
			return probe.Target{Kind: probe.Interface, Address: "isolationtest9"}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := tc.target(t)
			target.Name = "x"
			in := probe.Input{Required: []probe.Target{target}, TimeoutMillis: 300}
			if tc.want == probe.Reached {
				in.TimeoutMillis = 3000
			}
			got := run(t, in).Results[0]
			if got.Outcome != tc.want {
				t.Fatalf("outcome = %s (%s), want %s", got.Outcome, got.Detail, tc.want)
			}
		})
	}
}

// A result records the time its attempt was given, which is what a later run
// compares a control against.
func TestRunRecordsTimeout(t *testing.T) {
	t.Parallel()

	target := probe.Target{Name: "x", Kind: probe.Interface, Address: "isolationtest9"}
	for given, want := range map[int]int{0: 2000, 1234: 1234, 60000: 60000} {
		got := run(t, probe.Input{Prohibited: []probe.Target{target}, TimeoutMillis: given})
		if r := got.Results[0]; r.TimeoutMillis != want {
			t.Errorf("TimeoutMillis %d: recorded %d, want %d", given, r.TimeoutMillis, want)
		}
	}
}

// The caller's end of the context interrupts a read that has long to wait.
func TestRunInterrupted(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	address := serve(t, "udp4", "127.0.0.1:0", func([]byte) []byte {
		cancel() // the probe has sent and is about to wait
		return nil
	})
	done := make(chan probe.Output, 1)
	go func() {
		out, _ := probe.Run(ctx, probe.Input{
			Required:      []probe.Target{{Name: "x", Kind: probe.UDP, Address: address}},
			TimeoutMillis: 60000,
		})
		done <- out
	}()
	// A third of the timeout is 20 s, far above this guard.
	guard, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	select {
	case out := <-done:
		if r := out.Results[0]; r.Outcome != probe.Failed || r.Level != isolation.Unknown {
			t.Errorf("result = %+v", r)
		}
	case <-guard.Done():
		t.Fatal("the read was not interrupted")
	}
}

// A canary that stops answering between the controls shows nothing.
func TestRunCanaryGone(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	in := probe.Input{Prohibited: []probe.Target{{Name: "canary", Kind: probe.TCP, Address: l.Addr().String(), Guarantee: isolation.NoHost}}}
	before := run(t, in).Observations()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	in.Control = before
	if r := run(t, in).Results[0]; r.Outcome != probe.Refused || r.Level != isolation.Unknown {
		t.Errorf("only a control before: %s %s, want refused and unknown", r.Outcome, r.Level)
	}
}

// The control is the same input, run where nothing is isolated.
func TestRunControl(t *testing.T) {
	t.Parallel()

	open := listen(t, "tcp4", "127.0.0.1:0")
	in := probe.Input{Prohibited: []probe.Target{{Name: "x", Kind: probe.TCP, Address: open, Guarantee: isolation.NoHost}}}

	first := run(t, in)
	if r := first.Results[0]; r.Level != isolation.Unknown || r.Required {
		t.Errorf("without a control: %+v, want unknown", r)
	}
	in.Control = first.Observations()
	if r := run(t, in).Results[0]; r.Level != isolation.Missing {
		t.Errorf("reached with a control: %+v, want missing", r)
	}
}

func TestRunInvalid(t *testing.T) {
	t.Parallel()

	ok := probe.Target{Name: "x", Kind: probe.TCP, Address: "192.0.2.1:80"}
	named := func(kind probe.Kind, address, query string) probe.Input {
		return probe.Input{Required: []probe.Target{{Name: "x", Kind: kind, Address: address, Query: query}}}
	}
	carrying := func(required bool, g isolation.Guarantee) probe.Input {
		t := ok
		t.Guarantee = g
		if required {
			return probe.Input{Required: []probe.Target{t}}
		}
		return probe.Input{Prohibited: []probe.Target{t}}
	}
	tests := map[string]probe.Input{
		"unknown guarantee":            carrying(false, "network.no_hots"),
		"required shows a prohibition": carrying(true, isolation.NoHost),
		"prohibited shows reachable":   carrying(false, isolation.GatewayReachable),
		"no name":                      {Required: []probe.Target{{Kind: probe.TCP, Address: "192.0.2.1:80"}}},
		"repeated name":                {Required: []probe.Target{ok}, Prohibited: []probe.Target{ok}},
		"unknown kind":                 named("ping", "192.0.2.1", ""),
		"host name":                    named(probe.TCP, "example.com:80", ""),
		"port zero":                    named(probe.UDP, "192.0.2.1:0", ""),
		"raw family":                   named(probe.Raw, "", ""),
		"packet address":               named(probe.Packet, "ipv4", ""),
		"route prefix":                 named(probe.Route, "192.0.2.0/24", ""),
		"no interface":                 named(probe.Interface, "", ""),
		"empty label":                  named(probe.DNS, "192.0.2.1:53", "a..b"),
		"long label":                   named(probe.DNS, "192.0.2.1:53", strings.Repeat("a", 64)),
		"only a dot":                   named(probe.DNS, "192.0.2.1:53", "."),
		"no targets":                   {},
		"empty lists":                  {Required: []probe.Target{}, Prohibited: []probe.Target{}},
		"only a control":               {Control: []probe.Observation{{Target: ok, Outcome: probe.Reached}}, TimeoutMillis: 100},
		"negative timeout":             {Required: []probe.Target{ok}, TimeoutMillis: -1},
		"long timeout":                 {Required: []probe.Target{ok}, TimeoutMillis: 60001},
		"too many":                     {Required: make([]probe.Target, 1001)},
	}
	for name, in := range tests {
		if _, err := probe.Run(t.Context(), in); !errors.Is(err, probe.ErrInvalidInput) {
			t.Errorf("%s: Run = %v, want ErrInvalidInput", name, err)
		}
	}
}

func TestRunCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out, err := probe.Run(ctx, probe.Input{Required: []probe.Target{{Name: "x", Kind: probe.Packet}}})
	if !errors.Is(err, context.Canceled) || len(out.Results) != 1 || out.Results[0].Level != isolation.Unknown {
		t.Errorf("Run = %+v, %v", out, err)
	}
}

func TestFindings(t *testing.T) {
	t.Parallel()

	result := func(name string, g isolation.Guarantee, level isolation.Level) probe.Result {
		return probe.Result{
			Target: probe.Target{Name: name, Guarantee: g},
			Level:  level, Reason: "r",
		}
	}
	out := probe.Output{Results: []probe.Result{
		result("a", isolation.NoHost, isolation.Enforced),
		result("b", isolation.NoHost, isolation.Unknown),
		result("c", isolation.NoHost, isolation.Missing),
		result("d", isolation.NoHost, isolation.Unknown),
		result("e", isolation.NoDirectTCP4, isolation.Enforced),
		result("f", isolation.NoDirectUDP, isolation.Enforced),
		result("g", isolation.NoDirectUDP, isolation.Unknown),
		result("h", "", isolation.Missing),
		result("i", "network.no_hots", isolation.Enforced),
		result("j", "network.no_zzz", isolation.Missing),
		// Decoded from elsewhere: a required target cannot show a prohibition.
		{
			Target:   probe.Target{Name: "k", Guarantee: isolation.NoMetadata},
			Required: true, Level: isolation.Enforced,
		},
		{
			Target:   probe.Target{Name: "l", Guarantee: isolation.GatewayReachable},
			Required: true, Level: isolation.Enforced,
		},
	}}
	got := out.Findings()
	want := []struct {
		guarantee isolation.Guarantee
		level     isolation.Level
		detail    string
	}{
		{isolation.NoDirectTCP4, isolation.Enforced, "targets tried: 1"},
		{isolation.NoDirectUDP, isolation.Unknown, "g: r"},
		{isolation.NoMetadata, isolation.Unknown, "k: a required target can only show gateway.reachable"},
		{isolation.NoHost, isolation.Missing, "b: r; c: r; d: r"},
		{isolation.GatewayReachable, isolation.Enforced, "targets tried: 1"},
		{"network.no_hots", isolation.Unknown, "i: no such guarantee"},
		{"network.no_zzz", isolation.Missing, "j: r"},
	}
	if len(got) != len(want) {
		t.Fatalf("Findings = %+v", got)
	}
	for i, w := range want {
		f := got[i]
		if f.Guarantee != w.guarantee || f.Level != w.level || f.Detail != w.detail ||
			!slices.Equal(f.Evidence, []isolation.Evidence{isolation.ByProbe}) {
			t.Errorf("finding %d = %+v, want %+v", i, f, w)
		}
	}
}

func TestServe(t *testing.T) {
	t.Parallel()

	address := listen(t, "tcp4", "127.0.0.1:0")
	in := `{"required":[{"name":"gateway","kind":"tcp","address":"` + address + `","guarantee":"gateway.reachable"}],"timeout_ms":5000}`
	var buf bytes.Buffer
	if err := probe.Serve(t.Context(), strings.NewReader(in+"\n"), &buf); err != nil {
		t.Fatal(err)
	}
	var out probe.Output
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 1 || out.Results[0].Level != isolation.Enforced || !out.Results[0].Required {
		t.Errorf("output = %s", buf.String())
	}
	if !strings.HasPrefix(buf.String(), `{"results":[{"target":{"name":"gateway","kind":"tcp",`) {
		t.Errorf("output = %s", buf.String())
	}

	// A document that runs, so that each case below fails for its own reason.
	const valid = `{"required":[{"name":"x","kind":"interface","address":"isolationtest9"}]}`
	for name, bad := range map[string]string{
		"not JSON":      "x",
		"empty":         "",
		"unknown field": `{"requird":[]}`,
		"two documents": valid + valid,
		"garbage after": valid + " x",
		"too large":     valid + strings.Repeat(" ", 1<<20),
		"invalid":       strings.TrimSuffix(valid, "}") + `,"timeout_ms":-1}`,
		"no targets":    `{}`,
		"null":          `null`,
		"empty list":    `{"required":[]}`,
	} {
		var w bytes.Buffer
		err := probe.Serve(t.Context(), strings.NewReader(bad), &w)
		if !errors.Is(err, probe.ErrInvalidInput) || w.Len() != 0 {
			t.Errorf("%s: Serve = %v, wrote %q", name, err, w.String())
		}
	}

	if err := probe.Serve(t.Context(), strings.NewReader(valid), failingWriter{}); !errors.Is(err, errWrite) {
		t.Errorf("Serve = %v, want the error of the writer", err)
	}
}

var errWrite = errors.New("write failed")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func FuzzServe(f *testing.F) {
	f.Add(`{"prohibited":[{"name":"a","kind":"tcp","address":"x"}]}`)
	f.Add(`{"control":[{"target":{"name":"a"},"outcome":"reached"}]}`)
	f.Fuzz(func(t *testing.T, data string) {
		// A canceled context: the input is read and checked, nothing is tried.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var w bytes.Buffer
		err := probe.Serve(ctx, strings.NewReader(data), &w)
		if w.Len() != 0 && err != nil {
			t.Errorf("wrote %q and failed: %v", w.String(), err)
		}
	})
}
