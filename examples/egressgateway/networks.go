package main

import (
	"context"
	"fmt"
	"net"
	"net/netip"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/dns"
	"github.com/aurimasniekis/go-x/network/egress"
)

// network is the transparent access of one workload: a DNS server and a TLS
// listener of its own. It stands for the isolated network a real workload is
// on, where the DNS server answers on port 53 and the gateway on 443.
type network struct {
	tls        net.Listener // on 127.0.0.1
	upstream   net.Listener // on [::1], the same port; see openNetworks
	packets    net.PacketConn
	streams    net.Listener
	tlsPort    uint16
	dnsPort    uint16
	tlsAddress string
	dnsAddress string
	names      *dns.Server
}

// openNetworks listens for every workload. The gateway connects upstream on
// the port the client connected to, and here that is a random one, so the fake
// upstream needs the same port on another address: [::1].
func (n *Node) openNetworks(ctx context.Context) error {
	var lc net.ListenConfig
	for _, w := range n.workloads {
		nw := &w.network
		err := pair(func() error {
			tlsListener, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
			if err != nil {
				return fmt.Errorf("tls: %w", err)
			}
			port := portOf(tlsListener.Addr())
			upstream, err := lc.Listen(ctx, "tcp6", netip.AddrPortFrom(netip.IPv6Loopback(), port).String())
			if err != nil {
				_ = tlsListener.Close()
				return fmt.Errorf("upstream on ::1: %w", err)
			}
			nw.tls, nw.upstream, nw.tlsPort, nw.tlsAddress = tlsListener, upstream, port, tlsListener.Addr().String()
			return nil
		})
		if err != nil {
			return fmt.Errorf("transparent listener: %w", err)
		}
		n.onStop(func() { _ = nw.tls.Close(); _ = nw.upstream.Close() })
		err = pair(func() error {
			streams, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
			if err != nil {
				return fmt.Errorf("tcp: %w", err)
			}
			packets, err := lc.ListenPacket(ctx, "udp4", streams.Addr().String())
			if err != nil {
				_ = streams.Close()
				return fmt.Errorf("udp: %w", err)
			}
			nw.streams, nw.packets, nw.dnsPort, nw.dnsAddress = streams, packets, portOf(streams.Addr()), streams.Addr().String()
			return nil
		})
		if err != nil {
			return fmt.Errorf("dns listener: %w", err)
		}
		n.onStop(func() { _ = nw.streams.Close(); _ = nw.packets.Close() })
		if nw.names, err = dns.NewServer(dns.Arrival(n.allowedName)); err != nil {
			return fmt.Errorf("dns server: %w", err)
		}
	}
	return nil
}

// pair retries to get two listeners on one random port, which another program
// can take in between.
func pair(listen func() error) error {
	var err error
	for range 10 {
		if err = listen(); err == nil {
			return nil
		}
	}
	return err
}

func portOf(a net.Addr) uint16 {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return 0
	}
	return ap.Port()
}

// inspection is how TLS is handled: everything is inspected, except that a
// grant may tunnel one host, on the port of each listener. The rules and the
// gateway's tunnel exceptions are both made from it.
func (n *Node) inspection() egress.InspectionSettings {
	s := egress.InspectionSettings{Mode: egress.InspectionRequired}
	for _, w := range n.workloads {
		s.Exceptions = append(s.Exceptions, egress.Exception{Host: hostPinned, Port: w.network.tlsPort})
	}
	return s
}

func (n *Node) serveNetworks(ctx context.Context) {
	for _, w := range n.workloads {
		nw := &w.network
		n.runLogged(ctx, "transparent listener "+nw.tlsAddress, func(ctx context.Context) error {
			return n.gateway.ServeTransparent(ctx, nw.tls, gateway.Transparent{
				Services: map[uint16]gateway.Service{nw.tlsPort: gateway.ServiceTLS},
			})
		})
		n.runLogged(ctx, "dns over udp "+nw.dnsAddress, func(ctx context.Context) error { return nw.names.ServePacket(ctx, nw.packets) })
		n.runLogged(ctx, "dns over tcp "+nw.dnsAddress, func(ctx context.Context) error { return nw.names.Serve(ctx, nw.streams) })
	}
}

// allowedName asks the rules whether the asker may have an address for the
// name. An allowed name resolves to the address the query arrived at, so the
// client comes to the gateway; nothing is looked up. The connection is decided
// again when it arrives.
func (n *Node) allowedName(ctx context.Context, q dns.Query) (bool, error) {
	id, err := n.identityAt(ctx, net.UDPAddrFromAddrPort(q.Local))
	if err != nil {
		return false, err
	}
	return n.resolves(ctx, id, q.Name)
}

// resolves says whether the name exists for the identity, and records it if
// the rules want that.
func (n *Node) resolves(ctx context.Context, id gateway.Identity, name string) (bool, error) {
	r, err := n.decider.Resolve(ctx, id, name)
	if err != nil {
		return false, err
	}
	if r.Allow && r.AuditRequired {
		err := n.audit.recorder.Record(context.WithoutCancel(ctx), audit.Event{
			Action: "dns.resolve", Actor: audit.Actor{Kind: audit.KindService, ID: id.ID},
			Target: audit.Target{Kind: "name", ID: name},
		})
		if err != nil {
			return false, err
		}
	}
	return r.Allow, nil
}
