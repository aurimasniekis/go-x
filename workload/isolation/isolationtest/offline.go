package isolationtest

import (
	"net/netip"
	"slices"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// offline is the launch of the fixture without what needs a network.
func (r *run) offline(name string, generation int64) isolation.Launch {
	l := r.launch(name, generation)
	l.Ports, l.DNS, l.Subnet, l.GatewayToken = nil, false, netip.Prefix{}, nil
	return l
}

// noNetworkPlatform returns the platform of the fixture as one that runs
// workloads without a network.
func (r *run) noNetworkPlatform() (isolation.NoNetworkPlatform, bool) {
	p, ok := r.f.Platform.(isolation.NoNetworkPlatform)
	if !ok {
		r.missing(noNetworkLacking)
	}
	return p, ok
}

// rejected requires that a launch is not prepared and that nothing is left.
func (r *run) rejected(what string, prepare preparer, l isolation.Launch) {
	left := r.leftovers()
	in, err := prepare(r.next(), l)
	if err == nil {
		r.violate("%s succeeded", what)
		if in != nil {
			r.cleanup(in)
			r.close(in)
		}
	}
	left(what)
}

func (r *run) ports() {
	p, ok := r.noNetworkPlatform()
	if !ok {
		return
	}
	l := r.launch("ports", 1)
	l.Ports = []uint16{}
	r.rejected("Prepare with an empty list of ports", p.Prepare, l)
	l = r.offline("ports-offline", 1)
	l.Ports = []uint16{}
	r.rejected("PrepareNoNetwork with an empty list of ports", p.PrepareNoNetwork, l)
}

// offlineReport checks a report of a workload without a network.
func (r *run) offlineReport(from string, report isolation.Report) {
	r.report(from, report, r.f.Launch.Profile)
	if !report.NoNetwork {
		r.violate("the report of %s does not say NoNetwork", from)
	}
}

// onlineReport requires that a report of a workload with a network does not
// claim to have none.
func (r *run) onlineReport(from string, report isolation.Report) {
	if report.NoNetwork {
		r.violate("the report of %s says NoNetwork for a workload with a network", from)
	}
}

func (r *run) noNetwork() {
	p, ok := r.noNetworkPlatform()
	if !ok {
		return
	}
	profile := r.f.Launch.Profile

	left := r.leftovers()
	report, err := p.ValidateNoNetwork(r.next(), profile)
	if err != nil {
		r.violate("ValidateNoNetwork failed: %v", err)
	} else {
		r.offlineReport("ValidateNoNetwork", report)
	}
	left("ValidateNoNetwork")

	// Neither mode shows up in the other.
	if report, err := p.Validate(r.next(), profile); err != nil {
		r.violate("Validate failed: %v", err)
	} else {
		r.onlineReport("Validate", report)
	}
	if in, ok := r.prepare(p, r.launch("online", 1)); ok {
		r.onlineReport("an instance of Prepare", in.Report())
		r.close(in)
	}

	r.excludes("ValidateNoNetwork", "PrepareNoNetwork", p.ValidateNoNetwork, p.PrepareNoNetwork,
		r.offline("state", 1))
	r.networkRejected(p)
	r.offlineRun(p)
	r.offlineSweep(p)
}

// networkRejected requires that PrepareNoNetwork refuses everything that needs
// a network.
func (r *run) networkRejected(p isolation.NoNetworkPlatform) {
	with := r.offline("rejected", 1)

	ports := with
	ports.Ports = []uint16{8443}
	r.rejected("PrepareNoNetwork with ports", p.PrepareNoNetwork, ports)
	dns := with
	dns.DNS = true
	r.rejected("PrepareNoNetwork with DNS", p.PrepareNoNetwork, dns)
	subnet := with
	subnet.Subnet = netip.MustParsePrefix("10.231.77.0/24")
	r.rejected("PrepareNoNetwork with a subnet", p.PrepareNoNetwork, subnet)
	token := with
	token.GatewayToken = r.launch("rejected", 1).GatewayToken
	r.rejected("PrepareNoNetwork with a gateway token", p.PrepareNoNetwork, token)
}

// offlineRun follows a workload without a network from Prepare to Close.
func (r *run) offlineRun(p isolation.NoNetworkPlatform) {
	left := r.leftovers()
	l := r.offline("run", 1)
	in, ok := r.prepareWith(p.PrepareNoNetwork, l)
	if !ok {
		return
	}
	r.offlineReport("the instance", in.Report())
	if !r.start(in) {
		return
	}
	if s, ok := r.state(l); ok && !s.Running {
		r.violate("the workload does not run after Start")
	}
	r.exits(in, l)
	r.close(in)
	left("Close of a workload without a network")
}

// exits ends a running workload by itself, if the fixture can, and requires
// that the platform takes it for that and not for a broken one.
func (r *run) exits(in isolation.Instance, l isolation.Launch) bool {
	if r.f.Exit == nil {
		r.missing("no Exit hook")
		return false
	}
	if err := r.f.Exit(r.next(), l); err != nil {
		r.missing("Exit hook failed: " + err.Error())
		return false
	}
	if _, err := in.Wait(r.next()); err != nil {
		r.violate("Wait for a workload that ended by itself failed: %v", err)
	}
	if b := in.Broken(); b != nil && closed(b) {
		r.violate("Broken is closed for a workload that ended by itself")
	}
	return true
}

// offlineSweep requires that Sweep removes a workload without a network that
// ended and was not closed.
func (r *run) offlineSweep(p isolation.NoNetworkPlatform) {
	left := r.leftovers()
	l := r.offline("sweep", 1)
	in, ok := r.prepareWith(p.PrepareNoNetwork, l)
	if !ok || !r.start(in) {
		return
	}
	r.exits(in, l)
	var sweeper isolation.Platform = p
	if r.f.Restart == nil {
		r.missing("no Restart hook")
	} else {
		sweeper = r.f.Restart()
	}
	n, err := sweeper.Sweep(r.next(), func(id string, generation int64) bool {
		return id != l.ID || generation != l.Generation
	})
	if err != nil {
		r.violate("Sweep failed: %v", err)
		return
	}
	if n != 1 {
		r.violate("Sweep says it removed %d workload generations, want 1", n)
	}
	left("Sweep of a workload without a network")
}

func (r *run) noNetworkBroken() {
	p, ok := r.noNetworkPlatform()
	if !ok {
		return
	}
	if !slices.ContainsFunc(r.f.NoNetworkChanges, func(c Change) bool { return !c.Unreachable }) {
		r.missing("no NoNetworkChanges that leave the workload reachable")
	}
	for i, change := range r.f.NoNetworkChanges {
		if !change.Unreachable {
			r.refusesAfter(p.PrepareNoNetwork, r.offline("change", int64(i+1)), change)
			r.restore(r.offline("change", int64(i+1)), change)
		}
		r.breaksAfter(p.PrepareNoNetwork, r.offline("break", int64(i+1)), change)
	}
}
