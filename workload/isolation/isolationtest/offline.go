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

// offlineMode is the mode of ValidateNoNetwork and PrepareNoNetwork.
func (r *run) offlineMode(p isolation.NoNetworkPlatform) mode {
	return mode{
		validateName: "ValidateNoNetwork", prepareName: "PrepareNoNetwork",
		suffix:   " without a network",
		validate: p.ValidateNoNetwork, prepare: p.PrepareNoNetwork, launch: r.offline,
		partial: true,
	}
}

// noNetworkPlatform returns the platform of the fixture as one that runs
// workloads without a network. A fixture with hooks for that mode says that
// the platform means to be one.
func (r *run) noNetworkPlatform() (isolation.NoNetworkPlatform, bool) {
	p, ok := r.f.Platform.(isolation.NoNetworkPlatform)
	switch {
	case ok:
	case r.f.meansNoNetwork():
		r.violate("the fixture has NoNetworkChanges or WayOut, but %s", noNetworkLacking)
	default:
		r.missing(noNetworkLacking)
	}
	return p, ok
}

// wayOut requires that Fixture.WayOut answers want for a workload.
func (r *run) wayOut(l isolation.Launch, want bool, after string) {
	if r.f.WayOut == nil {
		r.missing("no WayOut hook")
		return
	}
	got, err := r.f.WayOut(r.next(), l)
	switch {
	case err != nil:
		r.missing("WayOut hook failed: " + err.Error())
	case got && !want:
		r.violate("the workload has a way out to a network after %s", after)
	case !got && want:
		// The control of the other answer.
		r.missing("WayOut finds no way out for a workload with a network, so it shows nothing")
	}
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
	online := r.launch("online", 1)
	if in, ok := r.prepare(p, online); ok {
		r.onlineReport("an instance of Prepare", in.Report())
		r.wayOut(online, true, "Prepare")
		r.close(in)
	}

	r.excludes("ValidateNoNetwork", "PrepareNoNetwork", p.ValidateNoNetwork, p.PrepareNoNetwork,
		r.offline("state", 1))
	r.networkRejected(p)

	// What the rules failed-steps, close, waivers and generations require.
	m := r.offlineMode(p)
	if r.failedStepsOf(m) == 0 {
		r.missing("no Failure makes PrepareNoNetwork fail")
	}
	r.closing(m)
	r.blankWaiver(m)
	r.preparedTwice(m)

	r.offlineRun(p)
	r.offlineSweep(p)
}

// preparedTwice requires that a generation cannot be prepared twice.
func (r *run) preparedTwice(m mode) {
	l := m.launch("twice", 1)
	in, ok := r.prepareWith(m.prepare, l)
	if !ok {
		return
	}
	before, listed := r.objects()
	if again, err := m.prepare(r.next(), l); err == nil {
		r.violate("a generation%s was prepared twice", m.suffix)
		if again != nil {
			r.cleanup(again)
		}
	} else if listed {
		r.kept(before, "a refused second "+m.prepareName)
	}
	r.close(in)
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
	r.wayOut(l, false, "PrepareNoNetwork")
	if !r.start(in) {
		return
	}
	r.wayOut(l, false, "Start")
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
