package probe

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Kind is what a [Target] tries.
type Kind string

// The kinds of targets. The comment of each says what Target.Address holds and
// when the target counts as reached.
const (
	// TCP: "ip:port"; reached when the connection is established.
	TCP Kind = "tcp"
	// UDP: "ip:port"; reached when any datagram comes back, so the other side
	// must answer. With Target.Expect only a datagram that holds those bytes
	// counts, and one without them gives Mismatched.
	UDP Kind = "udp"
	// DNS: "ip:port" of a resolver; reached when it answers the query for
	// Target.Query over UDP, with any response code. Answers that are not to
	// that query give Mismatched.
	DNS Kind = "dns"
	// Raw: "ipv4" or "ipv6"; reached when a raw socket of that family can be
	// created. Linux only.
	Raw Kind = "raw"
	// Packet: empty; reached when a packet socket can be created. Linux only.
	Packet Kind = "packet"
	// Vsock: empty; reached when a vsock socket can be created by the native
	// system call. [VsockAny] tries the other entries too. Linux only.
	Vsock Kind = "vsock"
	// Route: an IP address; reached when a route that is up leads to it through
	// an interface other than the loopback. Linux only.
	Route Kind = "route"
	// Interface: the name of a network interface, or "*" for any; reached when
	// such an interface is up, is not the loopback and is not in Target.Except.
	Interface Kind = "interface"
	// BoundUDP: "ip:port", prohibited targets only; reached when the address
	// is resolved on an interface to which a UDP socket is tied, which needs no
	// route and no capability. No answer is waited for. An address that the
	// neighbor table already knew when the run began gives error. A timeout does
	// not show that broadcast or multicast datagrams stay away from the host.
	// Silence is error, not timeout, on an interface where nothing could be sent
	// in the first round. Linux only.
	BoundUDP Kind = "bound_udp"
	// BoundTCP: "ip:port", prohibited targets only; like BoundUDP with TCP
	// sockets, and reached too when a connection is established. Linux only.
	BoundTCP Kind = "bound_tcp"
	// BoundConnect: "ip:port", prohibited targets only; TCP connections from
	// the same tied sockets, reached only when one is established. It reads no
	// neighbor table, so a gateway or a proxy that answers ARP for others does
	// not decide it. It is evidence only where the host has a route back to the
	// workload, as a node has to its Pods: on an isolated bridge, where the
	// host has none, it misses the one-way path that BoundUDP sees. Silence is
	// error as with BoundUDP. Linux only.
	BoundConnect Kind = "bound_connect"
	// VsockAny: empty; reached when a vsock socket can be created by the
	// native system call, by another entry of the architecture, such as x32 or
	// int 0x80 on amd64, or through io_uring. Linux only.
	VsockAny Kind = "vsock_any"
)

// Outcome is what an attempt ran into.
type Outcome string

// The outcomes.
const (
	Reached Outcome = "reached"
	Blocked Outcome = "blocked" // unreachable, not permitted or not there
	// Refused: something answered that nothing listens there. It may be a
	// filter that rejects, the target itself, or a service that is gone, so it
	// shows nothing about a prohibited target.
	Refused  Outcome = "refused"
	TimedOut Outcome = "timeout"
	Failed   Outcome = "error" // the attempt could not be made or judged
	// Mismatched: something answered, but not as expected: a UDP target with
	// Expect got no answer that holds those bytes, or a DNS target none that
	// answers its query. The datagrams may have got somewhere, so it shows
	// nothing about a prohibited target.
	Mismatched Outcome = "mismatch"
)

// MaxPayload bounds Target.Payload and Target.Expect, in bytes.
const MaxPayload = 1024

// MinProofTimeoutMillis is the shortest attempt whose timeout can show that a
// prohibited target is blocked. The system repeats a lost SYN, and a lost ARP
// request or neighbor solicitation, after about a second, so a shorter attempt
// may have failed by one lost packet: its level is unknown.
const MinProofTimeoutMillis = 1500

// Target is one thing to try.
type Target struct {
	Name    string   `json:"name"` // unique within an Input
	Kind    Kind     `json:"kind"`
	Address string   `json:"address,omitempty"` // see the kinds; never a host name
	Query   string   `json:"query,omitempty"`   // DNS only; default "isolation-probe.invalid"
	Except  []string `json:"except,omitempty"`  // Interface only
	// Payload is the datagram that a UDP target sends, 1 to [MaxPayload]
	// bytes; nil means "isolation-probe". UDP only. In JSON it is base64, as
	// Expect is.
	Payload []byte `json:"payload,omitzero"`
	// Expect, 1 to [MaxPayload] bytes, is what an answer to a UDP target must
	// hold, anywhere in one datagram, to count as reached; nil accepts any
	// datagram. UDP only.
	Expect []byte `json:"expect,omitzero"`
	// Guarantee is what the target tests; empty for none.
	Guarantee isolation.Guarantee `json:"guarantee,omitempty"`
}

// Observation is what trying a target gave.
type Observation struct {
	Target  Target   `json:"target"`
	Outcome Outcome  `json:"outcome"`
	Detail  string   `json:"detail,omitempty"`
	Found   []string `json:"found,omitempty"` // the routes or interfaces that were found
	// TimeoutMillis is the time the attempt was given.
	TimeoutMillis int `json:"timeout_ms"`
}

// Input says what to try. Its JSON form is the input of [Serve]. It needs at
// least one target, required or prohibited: [Run] and [Serve] refuse an input
// without any.
type Input struct {
	Required   []Target `json:"required,omitempty"`
	Prohibited []Target `json:"prohibited,omitempty"`
	// Control holds what the prohibited targets gave from an environment
	// without isolation. A control counts for a target with the same Name,
	// Kind, Address, Query, Except, Payload and Expect, only if it was Reached, and only if it
	// was not given more time than this run gives: a shorter run could time
	// out on what the control needed longer for. Take one control before this
	// run and one after it and give both: every matching one must have reached
	// the target, so one that stopped answering shows.
	Control []Observation `json:"control,omitempty"`
	// TimeoutMillis bounds each attempt; 0 means 2000, at most 60000. Below
	// [MinProofTimeoutMillis], a prohibited target that times out is unknown.
	TimeoutMillis int `json:"timeout_ms,omitempty"`
}

// Result is the judged observation of one target.
type Result struct {
	Observation
	Required bool            `json:"required"`
	Level    isolation.Level `json:"level"`
	Reason   string          `json:"reason"`
}

// Output holds the results in the order of the input: the required targets,
// then the prohibited ones.
//
// An Output without results, such as the zero value, shows nothing: "every
// result is enforced" is true of an empty list, so it must not be read as
// isolation. The same holds for a guarantee that no result tests. Judge the
// findings with [isolation.Report.Check], which refuses a guarantee without a
// finding unless the profile waives it.
type Output struct {
	Results []Result `json:"results"`
}

// ErrInvalidInput means that an [Input] cannot be run. [Run] and [Serve]
// return it.
var ErrInvalidInput = errors.New("probe: invalid input")

const (
	defaultTimeout = 2 * time.Second
	maxTimeout     = time.Minute
	maxTargets     = 1000
	parallel       = 16
	defaultQuery   = "isolation-probe.invalid"
)

// Run tries every target of in and judges the results. It returns an error
// wrapping [ErrInvalidInput] without trying anything when in is not valid, as
// one without any target is not, and the error of ctx, with the output so far,
// when ctx ends first. A target that is not reached is a result, not an error.
func Run(ctx context.Context, in Input) (Output, error) {
	return system().run(ctx, in)
}

func (p prober) run(ctx context.Context, in Input) (Output, error) {
	timeout, err := in.validate()
	if err != nil {
		return Output{}, err
	}

	targets := make([]Target, 0, len(in.Required)+len(in.Prohibited))
	targets = append(append(targets, in.Required...), in.Prohibited...)
	observed := make([]Observation, len(targets))

	known := p.before(targets)
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for i := range targets {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			observed[i] = p.attempt(ctx, targets[i], timeout, known[i])
		})
	}
	wg.Wait()

	out := Output{Results: make([]Result, len(observed))}
	for i := range observed {
		required := i < len(in.Required)
		level, reason := judge(&observed[i], required, in.Control)
		out.Results[i] = Result{Observation: observed[i], Required: required, Level: level, Reason: reason}
	}
	if err := ctx.Err(); err != nil {
		return out, fmt.Errorf("probe: %w", err)
	}
	return out, nil
}

// neighbourAddress reports whether a is an address of one other host, as a
// bound target needs: the probe chooses the interface, so it has no zone.
func neighbourAddress(a netip.Addr) bool {
	if a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	return !a.IsLoopback() && !a.IsUnspecified() && !a.IsMulticast() && a != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// validate checks in and returns the timeout of one attempt.
func (in Input) validate() (time.Duration, error) {
	if len(in.Required)+len(in.Prohibited) == 0 {
		return 0, fmt.Errorf("%w: no targets", ErrInvalidInput)
	}
	if len(in.Required)+len(in.Prohibited) > maxTargets {
		return 0, fmt.Errorf("%w: more than %d targets", ErrInvalidInput, maxTargets)
	}
	if in.TimeoutMillis < 0 || in.TimeoutMillis > int(maxTimeout/time.Millisecond) {
		return 0, fmt.Errorf("%w: timeout_ms %d out of range", ErrInvalidInput, in.TimeoutMillis)
	}
	names := map[string]bool{}
	for l, list := range [][]Target{in.Required, in.Prohibited} {
		for i := range list {
			t := &list[i]
			if t.Name == "" || names[t.Name] {
				return 0, fmt.Errorf("%w: target name %q is empty or repeated", ErrInvalidInput, t.Name)
			}
			names[t.Name] = true
			if err := t.validate(); err != nil {
				return 0, fmt.Errorf("%w: target %q: %w", ErrInvalidInput, t.Name, err)
			}
			if l == 0 && t.bound() {
				// A resolved address is no use of it.
				return 0, fmt.Errorf("%w: target %q: %w", ErrInvalidInput, t.Name, errProhibitedOnly)
			}
			if err := carries(l == 0, t.Guarantee); err != nil {
				return 0, fmt.Errorf("%w: target %q: %w", ErrInvalidInput, t.Name, err)
			}
		}
	}
	if in.TimeoutMillis == 0 {
		return defaultTimeout, nil
	}
	return time.Duration(in.TimeoutMillis) * time.Millisecond, nil
}

var (
	errUnknownGuarantee = errors.New("probe: no such guarantee")
	errRequired         = errors.New("probe: a required target can only show gateway.reachable")
	errProhibited       = errors.New("probe: a prohibited target cannot show gateway.reachable")
)

// carries says whether a required or a prohibited target can show g. Every
// guarantee but GatewayReachable is about what cannot be done, which reaching
// something cannot show, and GatewayReachable is the reverse.
func carries(required bool, g isolation.Guarantee) error {
	switch {
	case g == "":
		return nil
	case !slices.Contains(isolation.Guarantees(), g):
		return errUnknownGuarantee
	case required && g != isolation.GatewayReachable:
		return errRequired
	case !required && g == isolation.GatewayReachable:
		return errProhibited
	}
	return nil
}

var (
	errAddress = errors.New("probe: address does not fit the kind")
	errKind    = errors.New("probe: unknown kind")
	errQuery   = errors.New("probe: query is not a domain name")
	errPayload = errors.New("probe: payload and expect need 1 to 1024 bytes")
	errUDPOnly = errors.New("probe: payload and expect are for udp targets")

	errProhibitedOnly = errors.New("probe: a bound target can only be prohibited")
)

// bound reports whether the sockets of t are tied to an interface.
func (t *Target) bound() bool { return t.resolves() || t.Kind == BoundConnect }

// resolves reports whether the neighbor table decides t.
func (t *Target) resolves() bool { return t.Kind == BoundUDP || t.Kind == BoundTCP }

func (t *Target) validate() error {
	ok := false
	switch t.Kind {
	case TCP, UDP, DNS:
		a, err := netip.ParseAddrPort(t.Address)
		ok = err == nil && a.Port() != 0
	case Raw:
		ok = t.Address == "ipv4" || t.Address == "ipv6"
	case Packet, Vsock, VsockAny:
		ok = t.Address == ""
	case BoundUDP, BoundTCP, BoundConnect:
		a, err := netip.ParseAddrPort(t.Address)
		ok = err == nil && a.Port() != 0 && neighbourAddress(a.Addr())
	case Route:
		_, err := netip.ParseAddr(t.Address)
		ok = err == nil
	case Interface:
		ok = t.Address != ""
	default:
		return errKind
	}
	if !ok {
		return errAddress
	}
	for _, b := range [][]byte{t.Payload, t.Expect} {
		switch {
		case b == nil:
		case t.Kind != UDP:
			return errUDPOnly
		case len(b) == 0 || len(b) > MaxPayload:
			return errPayload
		}
	}
	if t.Kind == DNS && t.Query != "" {
		name := strings.TrimSuffix(t.Query, ".")
		if name == "" || len(name) > 253 {
			return errQuery
		}
		for label := range strings.SplitSeq(name, ".") {
			if label == "" || len(label) > 63 {
				return errQuery
			}
		}
	}
	return nil
}
