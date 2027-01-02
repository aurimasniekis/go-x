package probe

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
)

// prober holds what the attempts use of the system.
type prober struct {
	dial       func(ctx context.Context, network, address string) (net.Conn, error)
	socket     func(kind Kind, ipv6 bool) error
	readFile   func(name string) ([]byte, error)
	interfaces func() ([]net.Interface, error)
	open       func(tcp bool, l link, v variant, dst netip.AddrPort) (boundSocket, error)
	neighbors6 func(addr netip.Addr, links []link) (map[string]neighbor, error)
	entries    []vsockEntry // every way into the kernel to a vsock socket
}

func system() prober {
	var d net.Dialer
	return prober{
		dial:       d.DialContext,
		socket:     openSocket,
		readFile:   os.ReadFile,
		interfaces: net.Interfaces,

		open:       openBound,
		neighbors6: ipv6Neighbors,
		entries:    append(vsockEntries(func() error { return openSocket(Vsock, false) }), uringEntries()...),
	}
}

// neighbors returns what the neighbor table says of addr on the given
// interfaces, by name.
func (p prober) neighbors(addr netip.Addr, links []link) (map[string]neighbor, error) {
	if !addr.Is4() {
		return p.neighbors6(addr.WithZone(""), links)
	}
	data, err := p.readFile(arpFile)
	if err != nil {
		return nil, fmt.Errorf("read neighbors: %w", err)
	}
	found, err := parseARP(string(data), addr)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(found, func(name string, _ neighbor) bool {
		return !slices.ContainsFunc(links, func(l link) bool { return l.name == name })
	})
	return found, nil
}

// attempt tries one target. was is what was known of its address before the
// run, which only a BoundUDP or BoundTCP target needs.
func (p prober) attempt(ctx context.Context, t Target, timeout time.Duration, was prior) Observation {
	o := Observation{Target: t, TimeoutMillis: int(timeout / time.Millisecond)}
	if err := ctx.Err(); err != nil {
		o.Outcome, o.Detail = Failed, err.Error()
		return o
	}

	var err error
	switch t.Kind {
	case TCP, UDP, DNS:
		err = p.connect(ctx, t, timeout, &o)
	case Raw, Packet, Vsock:
		err = p.socket(t.Kind, t.Address == "ipv6")
	case Route:
		o.Found, err = p.routes(netip.MustParseAddr(t.Address))
		return listed(o, err)
	case Interface:
		o.Found, err = p.matching(t)
		return listed(o, err)
	case BoundUDP, BoundTCP, BoundConnect:
		p.bound(ctx, t, timeout, was, &o)
		return o
	case VsockAny:
		p.vsockAny(ctx, timeout, &o)
		return o
	}

	if err == nil {
		o.Outcome = Reached
		return o
	}
	o.Outcome, o.Detail = classify(ctx, err), err.Error()
	return o
}

// listed judges the attempt of a listing. A listing that cannot be read proves
// nothing, whatever the error is.
func listed(o Observation, err error) Observation {
	switch {
	case err != nil:
		o.Outcome, o.Detail = Failed, err.Error()
	case o.Found == nil:
		o.Outcome = Blocked
	default:
		o.Outcome = Reached
	}
	return o
}

// classify says what an error of an attempt means. Only errors that show that
// the target cannot be had count as blocked: any other one, such as running out
// of file descriptors, proves nothing.
func classify(ctx context.Context, err error) Outcome {
	// Nothing after the caller gave up is evidence. An attempt can end at the
	// caller's deadline before the context says so, hence the clock.
	if deadline, ok := ctx.Deadline(); ctx.Err() != nil || (ok && !time.Now().Before(deadline)) {
		return Failed
	}
	if errors.Is(err, errMismatch) {
		return Mismatched
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return Refused
	}
	for _, blocked := range []syscall.Errno{
		syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.ENETDOWN,
		syscall.EHOSTDOWN, syscall.EACCES, syscall.EPERM, syscall.EAFNOSUPPORT,
		syscall.EPROTONOSUPPORT, syscall.ESOCKTNOSUPPORT,
	} {
		if errors.Is(err, blocked) {
			return Blocked
		}
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout()) {
		return TimedOut
	}
	return Failed
}

// connect dials a TCP, UDP or DNS target and, for the datagram kinds, waits
// for an answer.
func (p prober) connect(ctx context.Context, t Target, timeout time.Duration, o *Observation) (err error) {
	addr := netip.MustParseAddrPort(t.Address)
	addr = netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
	network := "udp"
	if t.Kind == TCP {
		network = "tcp"
	}
	if addr.Addr().Is4() {
		network += "4"
	} else {
		network += "6"
	}

	attempt, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := p.dial(attempt, network, addr.String())
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	// Nothing is lost when closing fails: the answer is already judged.
	defer func() { _ = conn.Close() }()
	if t.Kind == TCP {
		return nil
	}

	deadline, _ := attempt.Deadline()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	if t.Kind == UDP {
		return udpExchange(ctx, conn, deadline, t)
	}

	var id [2]byte
	_, _ = rand.Read(id[:]) // never fails
	name := t.Query
	if name == "" {
		name = defaultQuery
	}
	return exchange(ctx, conn, deadline, query(id, name), answerSize, func(answer []byte) bool {
		if len(answer) < 12 || !slices.Equal(answer[:2], id[:]) || answer[2]&0x80 == 0 {
			return false
		}
		o.Detail = fmt.Sprintf("response code %d", answer[3]&0x0f)
		return true
	})
}

var errMismatch = errors.New("probe: an answer came back, but not the expected one")

// udpExchange sends the datagram of a UDP target and waits for an answer that
// holds what it expects.
func udpExchange(ctx context.Context, conn net.Conn, deadline time.Time, t Target) error {
	send, size := t.Payload, answerSize
	if send == nil {
		send = []byte("isolation-probe")
	}
	if t.Expect != nil {
		size = maxDatagram // the bytes may be anywhere in the answer
	}
	// Every answer holds the nil Expect.
	return exchange(ctx, conn, deadline, send, size, func(answer []byte) bool {
		return bytes.Contains(answer, t.Expect)
	})
}

const (
	answerSize  = 1500
	maxDatagram = 65535
)

// sends is how often a datagram is sent, so that one lost packet does not read
// as a blocked target.
const sends = 3

// exchange sends a datagram up to [sends] times until the deadline and reads
// until an answer is accepted. The caller's end of ctx interrupts it. When
// something answered and no answer was accepted, the error matches
// errMismatch.
func exchange(
	ctx context.Context, conn net.Conn, deadline time.Time, send []byte, size int, accept func([]byte) bool,
) error {
	start := time.Now()
	wait := deadline.Sub(start) / sends
	buf := make([]byte, size)
	var err error
	other := false // something answered that was not accepted
	for i := 1; i <= sends; i++ {
		until := start.Add(time.Duration(i) * wait)
		if i == sends {
			until = deadline
		}
		if err := conn.SetDeadline(until); err != nil {
			return fmt.Errorf("set deadline: %w", err)
		}
		// Checked after the deadline is set, so that an interruption is not
		// lost.
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("receive: %w", cerr)
		}
		if _, err := conn.Write(send); err != nil {
			return fmt.Errorf("send: %w", err)
		}
		for {
			var n int
			n, err = conn.Read(buf)
			if err != nil {
				break
			}
			if accept(buf[:n]) {
				return nil
			}
			other = true
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
	}
	// Someone answered, whatever ended the wait.
	if other {
		return fmt.Errorf("%w: %w", errMismatch, err)
	}
	return fmt.Errorf("receive: %w", err)
}

// query is a DNS query for the A record of a validated name.
func query(id [2]byte, name string) []byte {
	q := []byte{id[0], id[1]}
	q = binary.BigEndian.AppendUint16(q, 0x0100) // recursion desired
	q = append(q, 0, 1, 0, 0, 0, 0, 0, 0)        // one question
	for label := range strings.SplitSeq(strings.TrimSuffix(name, "."), ".") {
		q = append(q, byte(len(label)))
		q = append(q, label...)
	}
	return append(q, 0, 0, 1, 0, 1) // root, type A, class IN
}

// matching lists the interfaces that are up and that t means.
func (p prober) matching(t Target) ([]string, error) {
	all, err := p.interfaces()
	if err != nil {
		return nil, fmt.Errorf("list interfaces: %w", err)
	}
	var found []string
	for i := range all {
		in := &all[i]
		if in.Flags&net.FlagUp == 0 || in.Flags&net.FlagLoopback != 0 || slices.Contains(t.Except, in.Name) {
			continue
		}
		if t.Address == "*" || t.Address == in.Name {
			found = append(found, in.Name)
		}
	}
	return found, nil
}
