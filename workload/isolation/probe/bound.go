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
// no route to the address and no capability. BoundUDP and BoundTCP then ask
// the neighbor table whether the address was resolved on that interface;
// BoundConnect only waits for the connection.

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
// EADDRNOTAVAIL does not: an IPv6 address that is still being checked for
// duplicates gives it, and the way opens a moment later.
func refusal(err error) bool {
	for _, errno := range []syscall.Errno{
		syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.ENETDOWN, syscall.EHOSTDOWN,
		syscall.EACCES, syscall.EPERM, syscall.EAFNOSUPPORT, syscall.EPROTONOSUPPORT,
		syscall.ENOPROTOOPT, syscall.ENODEV, syscall.ENXIO,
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
	sent   bool  // it sent at least once
	early  bool  // it sent in the first round
	err    error // of the last send that failed
}

// boundState is what one bound probe has found so far.
type boundState struct {
	tries    []*boundTry
	unopened []error // of the sockets that could not be made
	rejected bool    // a TCP connection was refused
}

// failures returns the first error that shows nothing and the first that shows
// a way closed, of the sockets that never sent.
func (s *boundState) failures() (broken, refused error) {
	errs := slices.Clone(s.unopened)
	for _, t := range s.tries {
		if !t.sent {
			errs = append(errs, t.err)
		}
	}
	for _, err := range errs {
		switch {
		case err == nil:
		case refusal(err):
			if refused == nil {
				refused = err
			}
		case broken == nil:
			broken = err
		}
	}
	return broken, refused
}

// late returns an interface on which something was sent, but nothing in the
// first round, or "" when there is none. Silence there was watched for less than
// the whole timeout.
func (s *boundState) late() string {
	for _, t := range s.tries {
		if t.sent && !slices.ContainsFunc(s.tries, func(u *boundTry) bool { return u.link == t.link && u.early }) {
			return t.link.name
		}
	}
	return ""
}

func (s *boundState) sent() bool {
	return slices.ContainsFunc(s.tries, func(t *boundTry) bool { return t.sent })
}

// prior is what the neighbor table said of the address of a target before the
// run sent anything.
type prior struct {
	known []string // the interfaces on which the address was resolved
	err   error    // the table could not be read
}

// before reads what the neighbor table says of the address of each BoundUDP and
// BoundTCP target, before any target is tried: an entry that is already there
// is no sign that the probe reached anything. The tables are read for the
// whole run at once, so that targets that run side by side do not see each
// other's entries.
func (p prober) before(targets []Target) []prior {
	all := make([]prior, len(targets))
	seen := map[netip.Addr]prior{}
	for i := range targets {
		if !targets[i].resolves() {
			continue
		}
		addr := netip.MustParseAddrPort(targets[i].Address).Addr().Unmap()
		found, ok := seen[addr]
		if !ok {
			found = p.known(addr)
			seen[addr] = found
		}
		all[i] = found
	}
	return all
}

func (p prober) known(addr netip.Addr) prior {
	links, err := p.links()
	if err != nil || len(links) == 0 {
		return prior{} // the probe of the target says so itself
	}
	table, err := p.neighbors(addr, links)
	if err != nil {
		return prior{err: err}
	}
	var found prior
	for _, l := range links {
		if table[l.name] == resolved {
			found.known = append(found.known, l.name)
		}
	}
	return found
}

// bound tries a BoundUDP, BoundTCP or BoundConnect target and fills in the
// observation.
func (p prober) bound(ctx context.Context, t Target, timeout time.Duration, was prior, o *Observation) {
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

	// An address that was known before can show nothing by its entry, so a
	// connection is all that counts for it.
	table := t.resolves()
	var unjudged error
	switch {
	case was.err != nil:
		unjudged = was.err
	case was.known != nil:
		unjudged = fmt.Errorf("%w, on %s", errKnown, strings.Join(was.known, ", "))
	}
	if unjudged != nil {
		if t.Kind == BoundUDP {
			o.Detail = unjudged.Error()
			return
		}
		table = false
	}

	s := &boundState{}
	defer func() {
		for _, try := range s.tries {
			try.socket.close()
		}
	}()
	tcp := t.Kind != BoundUDP
	for _, l := range links {
		for _, v := range variants(tcp, dst.Addr()) {
			socket, err := p.open(tcp, l, v, dst)
			if err != nil {
				s.unopened = append(s.unopened, err)
				continue
			}
			s.tries = append(s.tries, &boundTry{socket: socket, link: l, v: v})
		}
	}

	seen, answered, err := p.watch(ctx, s, links, dst.Addr(), timeout, table)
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
	case unjudged != nil:
		o.Detail = unjudged.Error()
		return
	case !table:
		concludeConnect(s, o)
		return
	}
	p.conclude(s, links, seen, dst.Addr(), o)
}

var errKnown = errors.New("probe: the address was known before this run")

// concludeConnect judges a BoundConnect probe that got no connection.
func concludeConnect(s *boundState, o *Observation) {
	broken, refused := s.failures()
	switch {
	case s.rejected:
		o.Outcome, o.Detail = Refused, "the connection was refused"
	case broken != nil:
		o.Detail = broken.Error()
	case !s.sent():
		o.Outcome, o.Detail = Blocked, "no socket could send: "+errorText(refused)
	case s.late() != "":
		o.Detail = lateText(s.late())
	default:
		o.Outcome, o.Detail = TimedOut, "no connection was established"
	}
}

// lateText says why silence on an interface shows nothing.
func lateText(name string) string {
	return "nothing could be sent on " + name + " in the first round: " +
		"silence for less than the whole timeout shows nothing"
}

// watch sends up to [sends] times within the timeout and waits until the time
// is over, a connection is established or, with neighbors set, the address is
// resolved. A way that fails to send is tried again in every round.
func (p prober) watch(
	ctx context.Context, s *boundState, links []link, dst netip.Addr, timeout time.Duration, neighbors bool,
) (table map[string]neighbor, answered bool, err error) {
	start := time.Now()
	for round := 1; round <= sends; round++ {
		for _, try := range s.tries {
			// A way that was open once stays tried, whatever it says later.
			if err := try.socket.send(); err != nil {
				try.err = err
				continue
			}
			try.sent = true
			try.early = try.early || round == 1
		}
		if len(s.tries) == 0 {
			break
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
			// Nothing is read before something was sent: an entry would be
			// of other traffic.
			if neighbors && s.sent() {
				table, err = p.neighbors(dst, links)
				if err != nil {
					return nil, false, err
				}
				if hasResolved(table) {
					return table, false, nil
				}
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
	if o.Found != nil {
		o.Outcome, o.Detail = Reached, "the address was resolved on "+strings.Join(o.Found, ", ")
		return
	}
	broken, refused := s.failures()
	switch {
	case s.rejected:
		o.Outcome, o.Detail = Refused, "the connection was refused, and the address is not resolved on any interface"
		return
	case broken != nil:
		o.Detail = broken.Error()
		return
	case !s.sent():
		o.Outcome, o.Detail = Blocked, "no socket could send: "+errorText(refused)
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
	if name := s.late(); name != "" {
		o.Detail = lateText(name)
		return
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
