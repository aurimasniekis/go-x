package isolation

import "slices"

// Guarantee names one property of an isolated workload. Callers store the
// names, so they never change.
type Guarantee string

// The guarantees. "The gateway" is the one destination a workload may reach.
const (
	// NoDirectTCP4: the workload cannot open a TCP connection over IPv4 to
	// anything but the gateway.
	NoDirectTCP4 Guarantee = "network.no_direct_ipv4"
	// NoDirectIPv6: the workload cannot connect to anything but the gateway
	// over IPv6.
	NoDirectIPv6 Guarantee = "network.no_direct_ipv6"
	// NoDirectUDP: the workload cannot exchange UDP datagrams with anything
	// but the gateway.
	NoDirectUDP Guarantee = "network.no_direct_udp"
	// NoForeignDNS: only the gateway answers the workload's DNS queries, and
	// no query of the workload reaches another resolver.
	NoForeignDNS Guarantee = "network.no_foreign_dns"
	// NoMetadata: the workload cannot reach the metadata service of a cloud
	// or an orchestrator.
	NoMetadata Guarantee = "network.no_metadata"
	// NoHost: the workload cannot reach the machine that runs it.
	NoHost Guarantee = "network.no_host"
	// NoNeighbours: the workload cannot reach other workloads or containers.
	NoNeighbours Guarantee = "network.no_neighbours" //nolint:misspell // the stored name
	// NoRawSockets: the workload cannot open raw or packet sockets.
	NoRawSockets Guarantee = "network.no_raw_sockets"
	// NoVsock: the workload cannot open a vsock socket to the host or the
	// hypervisor.
	NoVsock Guarantee = "host.no_vsock"
	// NoRouting: the gateway does not forward packets of the workload to
	// anywhere else.
	NoRouting Guarantee = "gateway.no_routing"
	// FixedNetwork: the workload cannot change its own network, for example by
	// adding an interface, an address or a route.
	FixedNetwork Guarantee = "network.cannot_change"
	// GatewayReachable: the gateway, and its DNS if asked for, answer the
	// workload.
	GatewayReachable Guarantee = "gateway.reachable"
	// ArrivalIdentity: the gateway can tell which workload a connection comes
	// from by where it arrives, which the workload cannot forge.
	ArrivalIdentity Guarantee = "gateway.arrival_identity"
	// VerifiedFirst: every check has passed before the workload's process
	// starts.
	VerifiedFirst Guarantee = "start.verified_before_start"
	// FailsClosed: when a part of the isolation fails, the workload loses
	// access instead of gaining it.
	FailsClosed Guarantee = "failure.closed"
)

// guarantees returns the guarantees in the order of reports and refusals.
func guarantees() [15]Guarantee {
	return [15]Guarantee{
		NoDirectTCP4, NoDirectIPv6, NoDirectUDP, NoForeignDNS, NoMetadata,
		NoHost, NoNeighbours, NoRawSockets, NoVsock, NoRouting, FixedNetwork,
		GatewayReachable, ArrivalIdentity, VerifiedFirst, FailsClosed,
	}
}

// Guarantees returns every guarantee of this package, in the order that
// refusals use. The slice is the caller's to change.
func Guarantees() []Guarantee {
	all := guarantees()
	return all[:]
}

// known reports whether g is a guarantee of this package.
func known(g Guarantee) bool {
	all := guarantees()
	return slices.Contains(all[:], g)
}

// remedy is the advice given when a finding has none of its own.
func remedy(g Guarantee) string {
	switch g {
	case NoDirectTCP4, NoDirectIPv6, NoDirectUDP, NoMetadata, NoNeighbours:
		return "attach the workload only to a network with no route but the one to the gateway"
	case NoForeignDNS:
		return "let the gateway be the only resolver of the workload and block every other one"
	case NoHost:
		return "use a network without an address of the host and without IPv6, set net.ipv4.conf.all.rp_filter " +
			"to 1 or 2 on that host, and do not share host namespaces"
	case NoRawSockets:
		return "drop the raw network capability of the workload"
	case NoVsock:
		return "block the vsock address family with a system call filter, or remove the vsock device"
	case NoRouting:
		return "turn packet forwarding off on the gateway"
	case FixedNetwork:
		return "drop the network administration capability and forbid network changes while the workload runs"
	case GatewayReachable:
		return "let the gateway listen on an address that the workload can reach"
	case ArrivalIdentity:
		return "give each workload its own arrival address or port at the gateway"
	case VerifiedFirst:
		return "prepare and check the isolation before the workload's process is created"
	case FailsClosed:
		return "stop the workload when a part of its isolation disappears"
	default:
		return "use a platform that reports this guarantee"
	}
}
