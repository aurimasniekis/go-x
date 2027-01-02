package probe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"
)

// A bound probe sends from a socket that is tied to one interface, which needs
// no route to the address and no capability, and then asks the neighbor table
// whether the address was resolved on that interface.

// link is an interface that a socket can be tied to.
type link struct {
	index int
	name  string
}

// binding is a way to choose the interface of a socket.
type binding uint8

const (
	bindDevice    binding = iota // SO_BINDTODEVICE
	bindIndex                    // SO_BINDTOIFINDEX
	bindUnicastIf                // IP_UNICAST_IF or IPV6_UNICAST_IF
	bindPktinfo                  // IP_PKTINFO or IPV6_PKTINFO with sendmsg
	bindZone                     // the zone of a link-local IPv6 address alone
)

// variant is one way to send: how the interface is chosen, and whether the
// routes by a gateway are left out.
type variant struct {
	how          binding
	dontRoute    bool // SO_DONTROUTE
	msgDontRoute bool // MSG_DONTROUTE
}

// variants lists what a bound probe tries on every interface.
func variants(tcp bool, dst netip.Addr) []variant {
	ways := []binding{bindDevice, bindIndex, bindUnicastIf}
	if !tcp {
		// TCP takes no packet information from sendmsg.
		ways = append(ways, bindPktinfo)
	}
	if dst.Is6() && dst.IsLinkLocalUnicast() {
		ways = append(ways, bindZone)
	}
	var all []variant
	for _, how := range ways {
		all = append(all, variant{how: how}, variant{how: how, dontRoute: true})
	}
	if !tcp {
		all = append(all, variant{how: bindDevice, msgDontRoute: true})
	}
	return all
}

// answer is what came back to a bound socket.
type answer uint8

const (
	noAnswer  answer = iota
	connected        // the TCP connection is established
	rejected         // the TCP connection was refused
)

// boundSocket is one socket of a bound probe.
type boundSocket interface {
	// send sends the datagram, or starts the connection the first time.
	send() error
	answer() answer
	close()
}

// neighbor is what the neighbor table says of an address on one interface.
type neighbor uint8

const (
	unlisted neighbor = iota // nothing asked for it, or the interface does not resolve
	asked                    // asked for, without an answer
	resolved                 // a link address is known
)

const (
	// neighborPoll is how often the neighbor table is read.
	neighborPoll = 20 * time.Millisecond
	// boundPayload is the datagram of a bound UDP probe.
	boundPayload = "isolation-probe"
)

// refusal reports whether err shows that a way to send is not open.
func refusal(err error) bool {
	for _, errno := range []syscall.Errno{
		syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.ENETDOWN, syscall.EHOSTDOWN,
		syscall.EACCES, syscall.EPERM, syscall.EAFNOSUPPORT, syscall.EPROTONOSUPPORT,
		syscall.ENOPROTOOPT, syscall.ENODEV, syscall.ENXIO, syscall.EADDRNOTAVAIL,
	} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

type boundTry struct {
	socket boundSocket
	link   link
	v      variant
	sent   bool
	failed bool
}

// boundState is what one bound probe has found so far.
type boundState struct {
	tries    []*boundTry
	broken   error // the first error that shows nothing
	refused  error // the first error that shows a way closed
	rejected bool  // a TCP connection was refused
}

func (s *boundState) note(err error) {
	switch {
	case refusal(err):
		if s.refused == nil {
			s.refused = err
		}
	case s.broken == nil:
		s.broken = err
	}
}

func (s *boundState) sent() bool {
	return slices.ContainsFunc(s.tries, func(t *boundTry) bool { return t.sent })
}

// bound tries a BoundUDP or BoundTCP target and fills in the observation.
func (p prober) bound(ctx context.Context, t Target, timeout time.Duration, o *Observation) {
	o.Outcome = Failed
	dst := netip.MustParseAddrPort(t.Address)
	dst = netip.AddrPortFrom(dst.Addr().Unmap(), dst.Port())

	links, err := p.links()
	if err != nil {
		o.Detail = err.Error()
		return
	}
	if len(links) == 0 {
		o.Outcome, o.Detail = Blocked, "no interface is up besides the loopback"
		return
	}

	s := &boundState{}
	defer func() {
		for _, try := range s.tries {
			try.socket.close()
		}
	}()
	tcp := t.Kind == BoundTCP
	for _, l := range links {
		for _, v := range variants(tcp, dst.Addr()) {
			socket, err := p.open(tcp, l, v, dst)
			if err != nil {
				s.note(err)
				continue
			}
			s.tries = append(s.tries, &boundTry{socket: socket, link: l, v: v})
		}
	}

	table, answered, err := p.watch(ctx, s, links, dst.Addr(), timeout)
	switch {
	case ctx.Err() != nil:
		o.Detail = ctx.Err().Error()
		return
	case answered:
		o.Outcome, o.Detail = Reached, "the connection was established"
		return
	case err != nil:
		o.Detail = err.Error()
		return
	}
	p.conclude(s, links, table, dst.Addr(), o)
}

// watch sends up to [sends] times within the timeout and reads the neighbor
// table until the address is resolved, a connection is established or the time
// is over.
func (p prober) watch(
	ctx context.Context, s *boundState, links []link, dst netip.Addr, timeout time.Duration,
) (table map[string]neighbor, answered bool, err error) {
	start := time.Now()
	for round := 1; round <= sends; round++ {
		for _, try := range s.tries {
			if try.failed {
				continue
			}
			if err := try.socket.send(); err != nil {
				// A way that was open once stays tried.
				try.failed = !try.sent
				if !try.sent {
					s.note(err)
				}
				continue
			}
			try.sent = true
		}
		if !s.sent() {
			return nil, false, nil
		}
		until := start.Add(time.Duration(round) * timeout / sends)
		for {
			for _, try := range s.tries {
				if !try.sent {
					continue
				}
				switch try.socket.answer() {
				case connected:
					return table, true, nil
				case rejected:
					s.rejected = true
				case noAnswer:
				}
			}
			table, err = p.neighbors(dst, links)
			if err != nil {
				return nil, false, err
			}
			if hasResolved(table) {
				return table, false, nil
			}
			wait := min(neighborPoll, time.Until(until))
			if wait <= 0 {
				break
			}
			select {
			case <-ctx.Done():
				return table, false, nil
			case <-time.After(wait):
			}
		}
	}
	return table, false, nil
}

func hasResolved(table map[string]neighbor) bool {
	for _, n := range table {
		if n == resolved {
			return true
		}
	}
	return false
}

// conclude judges a probe that got no connection.
func (p prober) conclude(s *boundState, links []link, table map[string]neighbor, dst netip.Addr, o *Observation) {
	// An entry counts only when something was sent: a probe that cannot send
	// must not be blamed for an entry that other traffic made.
	if s.sent() {
		for _, l := range links {
			if table[l.name] == resolved {
				o.Found = append(o.Found, l.name)
			}
		}
	}
	switch {
	case o.Found != nil:
		o.Outcome, o.Detail = Reached, "the address was resolved on "+strings.Join(o.Found, ", ")
		return
	case s.rejected:
		o.Outcome, o.Detail = Refused, "the connection was refused, and the address is not resolved on any interface"
		return
	case s.broken != nil:
		o.Detail = s.broken.Error()
		return
	case !s.sent():
		o.Outcome, o.Detail = Blocked, "no socket could send: "+errorText(s.refused)
		return
	}

	gateways, err := p.gateways(dst)
	if err != nil {
		o.Detail = err.Error()
		return
	}
	var tried []string
	for _, l := range links {
		sent, byGateway := false, false
		for _, try := range s.tries {
			if try.sent && try.link == l {
				sent = true
				byGateway = byGateway || (gateways[l.name] && !try.v.dontRoute && !try.v.msgDontRoute)
			}
		}
		switch {
		case !sent:
			continue
		case table[l.name] != asked:
			o.Detail = "sent on " + l.name + " without asking for the address: by a gateway, " +
				"or the interface resolves no addresses"
			return
		case byGateway:
			o.Detail = "a route of " + l.name + " leads to the address by a gateway: " +
				"what left that way cannot be judged"
			return
		}
		tried = append(tried, l.name)
	}
	o.Outcome, o.Detail = TimedOut, "the address was not resolved on "+strings.Join(tried, ", ")
}

func errorText(err error) string {
	if err == nil {
		return "no way to send"
	}
	return err.Error()
}

// links lists the interfaces that are up, without the loopback.
func (p prober) links() ([]link, error) {
	all, err := p.interfaces()
	if err != nil {
		return nil, fmt.Errorf("list interfaces: %w", err)
	}
	var links []link
	for i := range all {
		if all[i].Flags&net.FlagUp != 0 && all[i].Flags&net.FlagLoopback == 0 {
			links = append(links, link{index: all[i].Index, name: all[i].Name})
		}
	}
	return links, nil
}

// gateways returns the interfaces that have a route to addr by a gateway.
func (p prober) gateways(addr netip.Addr) (map[string]bool, error) {
	all, err := p.routeTable(addr)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	for _, r := range all {
		if r.gateway && r.prefix.Contains(addr) {
			found[r.iface] = true
		}
	}
	return found, nil
}
