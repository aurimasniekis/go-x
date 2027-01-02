package probe

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// retransmit is when a system that lost the first SYN, ARP request or neighbor
// solicitation gets it through with the next one: a little after a second.
const retransmit = 1030 * time.Millisecond

type lostSocket struct{ start time.Time }

func (*lostSocket) send() error { return nil }
func (*lostSocket) close()      {}
func (s *lostSocket) answer() answer {
	if time.Since(s.start) < retransmit {
		return noAnswer
	}
	return connected
}

// A peer that is there, behind a network that loses the first packet, must
// never be judged as not reachable.
func TestLostFirstPacket(t *testing.T) {
	t.Parallel()

	// tcp is a dial that succeeds with the second SYN only.
	tcp := func(m *machine) prober {
		p := m.prober()
		p.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			deadline, _ := ctx.Deadline()
			if time.Until(deadline) < retransmit {
				<-ctx.Done()
				return nil, os.ErrDeadlineExceeded
			}
			time.Sleep(retransmit)
			c, _ := net.Pipe()
			return c, nil
		}
		return p
	}
	connect := func(m *machine) prober {
		p := m.prober()
		start := time.Now()
		p.open = func(bool, link, variant, netip.AddrPort) (boundSocket, error) {
			return &lostSocket{start: start}, nil
		}
		return p
	}
	// arp is a neighbor table that resolves the address after the second
	// request only.
	arp := func(m *machine) prober {
		start := time.Now()
		m.arp = func(int) string {
			flags := "0x0"
			if time.Since(start) >= retransmit {
				flags = "0x2"
			}
			if m.reads == 1 {
				return arpHeader // before the run
			}
			return arpHeader + arpLine("192.0.2.1", flags, "eth0")
		}
		p := m.prober()
		read := p.readFile
		p.readFile = func(name string) ([]byte, error) {
			// No route by a gateway, which would decide the result.
			if name == routeFile4 {
				return []byte(routeHead), nil
			}
			return read(name)
		}
		return p
	}

	for name, tc := range map[string]struct {
		kind Kind
		make func(*machine) prober
	}{
		"tcp":           {TCP, tcp},
		"bound_connect": {BoundConnect, connect},
		"bound_tcp":     {BoundTCP, arp},
		"bound_udp":     {BoundUDP, arp},
	} {
		for millis, want := range map[int]struct {
			outcome Outcome
			level   isolation.Level
		}{
			1000: {TimedOut, isolation.Unknown},
			2000: {Reached, isolation.Missing},
		} {
			t.Run(name+"/"+strconv.Itoa(millis), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					target := Target{Name: "x", Kind: tc.kind, Address: "192.0.2.1:53"}
					out, err := tc.make(&machine{}).run(t.Context(), Input{
						Prohibited:    []Target{target},
						Control:       []Observation{{Target: target, Outcome: Reached, TimeoutMillis: millis}},
						TimeoutMillis: millis,
					})
					if err != nil {
						t.Fatal(err)
					}
					r := out.Results[0]
					if r.Outcome != want.outcome || r.Level != want.level {
						t.Errorf("%s in %d ms: %s %s (%s %s), want %s %s",
							name, millis, r.Outcome, r.Level, r.Detail, r.Reason, want.outcome, want.level)
					}
				})
			})
		}
	}
}

// The least time at which a timeout counts, whoever observed it.
func TestJudgeShortTimeout(t *testing.T) {
	t.Parallel()

	for _, kind := range allKinds() {
		target := Target{Name: "x", Kind: kind}
		control := []Observation{{Target: target, Outcome: Reached, TimeoutMillis: 1}}
		for millis, want := range map[int]isolation.Level{
			1:                           isolation.Unknown,
			MinProofTimeoutMillis - 1:   isolation.Unknown,
			MinProofTimeoutMillis:       isolation.Enforced,
			MinProofTimeoutMillis + 500: isolation.Enforced,
		} {
			o := Observation{Target: target, Outcome: TimedOut, TimeoutMillis: millis}
			if got, reason := judge(&o, false, control); got != want {
				t.Errorf("%s in %d ms = %s (%s), want %s", kind, millis, got, reason, want)
			}
			if got, _ := judge(&o, true, nil); got != isolation.Missing {
				t.Errorf("required %s in %d ms = %s, want missing", kind, millis, got)
			}
			// A clear answer needs no time.
			o.Outcome = Blocked
			if got, _ := judge(&o, false, control); got != isolation.Enforced {
				t.Errorf("blocked %s in %d ms = %s", kind, millis, got)
			}
		}
	}
}
