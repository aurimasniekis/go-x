package docker

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// preflight is what trying an engine gave.
type preflight struct {
	mode     netMode
	engine   engine
	at       time.Time
	helper   string // the helper image
	uplinkID string
	// hostAddress is an address of the engine's host, which a control reaches
	// from hostNetwork: the gateway address of the uplink, or, without a
	// network, of the preflight's ordinary one.
	hostAddress netip.Addr
	hostNetwork string
	// noNetwork is what was read back of the objects that were tried.
	noNetwork bool
	// prohibited are the targets that were tried from their namespace.
	prohibited []probe.Target
	findings   findings
	// epoch and boot are what the cache of this result rests on, besides the
	// identity of the engine and the age.
	epoch uint64
	boot  string
	// control is what the prohibited targets gave from ordinary containers.
	control []probe.Observation
	limits  limits
}

func (p *Platform) reportOf(pf *preflight, f findings, profile isolation.Profile) isolation.Report {
	r := f.report(pf.engine.String(), p.support(pf.engine), p.clock.Now()).WithWaivers(profile)
	if pf.mode == noNetwork {
		// There is no gateway to say anything about.
		r.Findings = slices.DeleteFunc(r.Findings, func(x isolation.Finding) bool {
			return strings.HasPrefix(string(x.Guarantee), "gateway.")
		})
	}
	r.NoNetwork = pf.noNetwork
	return adviseOffline(r, pf.mode)
}

// adviseOffline replaces advice of a report that is about workloads with a
// relay alone.
func adviseOffline(r isolation.Report, mode netMode) isolation.Report {
	for i := range r.Findings {
		if mode != viaRelay && r.Findings[i].Remedy == hostRemedy {
			r.Findings[i].Remedy = offlineHostRemedy
		}
	}
	return r
}

// check is Report.Check, and refuses too what an attempt reached unless
// WithAcceptReached accepts it: a waiver is for what cannot be shown. What was
// reached comes first.
func (p *Platform) check(r isolation.Report, f findings, profile isolation.Profile, mode netMode) error {
	err := r.Check(profile)
	problems := p.reached(f, profile, mode)
	if len(problems) == 0 {
		return err
	}
	first := len(problems)
	if refused, ok := errors.AsType[*isolation.RefusedError](err); ok {
		for _, other := range refused.Problems {
			if !slices.ContainsFunc(problems[:first], func(x isolation.Problem) bool { return x.Guarantee == other.Guarantee }) {
				problems = append(problems, other)
			}
		}
	}
	return &isolation.RefusedError{Platform: r.Platform, Problems: problems}
}

// forget drops the cached preflight, also one that is being made now.
func (p *Platform) forget() { p.epoch.Add(1) }

// boot changes when the engine starts again, which makes its default network
// anew unless it kept its containers running; it is empty on an engine without
// that network.
func (p *Platform) boot(ctx context.Context) string {
	n, err := p.inspectNetwork(ctx, DefaultUplinkNetwork)
	if err != nil {
		return ""
	}
	return n.ID + " " + n.Created
}

// refusedEngine refuses an engine as a whole.
func refusedEngine(platform, reason, remedy string) error {
	return &isolation.RefusedError{Platform: platform, Problems: []isolation.Problem{{Reason: reason, Remedy: remedy}}}
}

// current asks the engine what it is.
func (p *Platform) current(ctx context.Context) (engine, error) {
	e, err := p.engine(ctx)
	if says(err, "is too new") {
		return e, refusedEngine("docker", "the engine does not speak API "+apiVersion[2:],
			"use Docker Engine 28.0.0 or newer")
	}
	return e, err
}

// Validate tries the engine with throwaway objects: networks, a relay, a
// holder, probes and listeners to be refused, each with a control that reaches
// them from an ordinary container. It removes all of them. It returns the
// report, with an [*isolation.RefusedError] when the report does not pass p or
// an attempt reached what must not be (see [WithAcceptReached]). Nothing it finds is reused from an earlier call.
//
// The probe of the gateway is a TCP connection from a container on the uplink
// network; whether the gateway accepts a token shows only in Prepare.
func (p *Platform) Validate(ctx context.Context, profile isolation.Profile) (isolation.Report, error) {
	return p.validate(ctx, p.gatewayMode(), profile)
}

// ValidateNoNetwork is [Platform.Validate] for workloads without a network. It
// tries a holder in network mode none, with probes from its namespace and a
// control from ordinary containers, and needs no uplink network and no running
// gateway. Its report has NoNetwork set, has no finding of the gateway, and
// passes without a waiver where Validate needs one of network.no_host.
//
// The engine refuses to connect a network to such a workload directly, but not
// after "none" was disconnected from its holder; whoever can call the Engine
// API can do both, also while the workload runs. The platform does not prevent
// it: it reads back that nothing is attached, and breaks the workload on an
// event of the holder's network or at the next check. Between the change and
// the stop of the workload it can use the network.
func (p *Platform) ValidateNoNetwork(ctx context.Context, profile isolation.Profile) (isolation.Report, error) {
	return p.validate(ctx, noNetwork, profile)
}

func (p *Platform) validate(ctx context.Context, mode netMode, profile isolation.Profile) (isolation.Report, error) {
	pf, err := p.preflight(ctx, mode, false)
	if err != nil {
		return isolation.Report{}, err
	}
	r := p.reportOf(pf, pf.findings, profile)
	if err := p.check(r, pf.findings, profile, pf.mode); err != nil {
		return r, fmt.Errorf("docker: validate: %w", err)
	}
	return r, nil
}

// limitsOn says what of the configured limits an engine takes. A limit that
// the caller asked for and the engine cannot set is refused; the default limit
// on processes is left out there, and said so.
func (p *Platform) limitsOn(e engine) (limits, error) {
	l := limits{processes: p.processes, memory: p.memory, swap: e.swap}
	if l.processes > 0 && !e.pids {
		if p.processesSet {
			return l, refusedEngine(e.String(), "the engine cannot limit the number of processes",
				"give the engine control of the pids cgroup, or leave WithProcessLimit out")
		}
		p.log.Warn("docker: this engine cannot limit the number of processes of a workload", "engine", e.String())
		l.processes = 0
	}
	// The pipe's limit is the platform's own, not one that was asked for.
	switch {
	case !p.socketRelay:
	case e.memory:
		l.pipe = pipeMemory
	default:
		p.log.Warn("docker: this engine cannot limit the memory of a pipe", "engine", e.String())
	}
	if l.memory > 0 && !e.memory {
		return l, refusedEngine(e.String(), "the engine cannot limit memory",
			"give the engine control of the memory cgroup, or leave WithMemoryLimit out")
	}
	return l, nil
}

// preflight tries the engine, one at a time. With reuse it returns an earlier
// result for the same engine and version that is young enough, unless the
// engine has started again or [Platform.forget] dropped it.
func (p *Platform) preflight(ctx context.Context, mode netMode, reuse bool) (*preflight, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("docker: preflight: %w", err)
	}
	select {
	case p.preflightTurn <- struct{}{}:
		defer func() { <-p.preflightTurn }()
	case <-ctx.Done():
		return nil, fmt.Errorf("docker: preflight: %w", ctx.Err())
	}
	epoch := p.epoch.Load()
	e, err := p.current(ctx)
	if err != nil {
		return nil, err
	}
	boot := p.boot(ctx)
	// Each mode has a result of its own: one says nothing about the other.
	slot := &p.cached
	if mode == noNetwork {
		slot = &p.cachedNoNetwork
	}
	if cached := *slot; reuse && cached != nil && cached.engine.identity() == e.identity() &&
		cached.epoch == epoch && cached.boot == boot &&
		p.clock.Now().Sub(cached.at) < p.preflightTTL {
		return cached, nil
	}
	*slot = nil
	pf := &preflight{mode: mode, engine: e, at: p.clock.Now(), findings: findings{}, epoch: epoch, boot: boot}
	if p.support(e) == isolation.Unsupported {
		return nil, refusedEngine(e.String(), "only Linux engines on amd64 or arm64 are supported",
			"use a Linux engine")
	}
	// The platform passes its own profile; without seccomp nothing applies it.
	if !e.seccomp {
		return nil, violations{{
			Guarantee: isolation.NoVsock, Reason: "the engine has no seccomp",
			Remedy: "use an engine and a kernel with seccomp",
		}}.refuse(e.String())
	}
	if e.ownSeccomp {
		p.log.Warn("docker: "+ownSeccompNote, "engine", e.String())
	}
	if pf.limits, err = p.limitsOn(e); err != nil {
		return nil, err
	}
	if err := p.try(ctx, pf); err != nil {
		return nil, err
	}
	*slot = pf
	return pf, nil
}

// gatewayOf returns the IPv4 address of the host on a network, if it has one.
func gatewayOf(n networkInspect) netip.Addr {
	var gateway netip.Addr
	for _, c := range n.IPAM.Config {
		if a, err := netip.ParseAddr(c.Gateway); err == nil && a.Is4() {
			gateway = a
		}
	}
	return gateway
}

func (p *Platform) try(ctx context.Context, pf *preflight) (err error) {
	// A workload without a network has nothing to do with the uplink.
	if pf.mode != noNetwork {
		uplink, err := p.inspectNetwork(ctx, p.uplink)
		if err != nil {
			return fmt.Errorf("docker: uplink network: %w", err)
		}
		if uplink.Driver != "bridge" || uplink.Internal {
			return refusedEngine(pf.engine.String(), "the uplink network is not an ordinary bridge network",
				"use a bridge network with a route to the gateway")
		}
		pf.uplinkID, pf.hostNetwork, pf.hostAddress = uplink.ID, p.uplink, gatewayOf(uplink)
	}
	if pf.helper, err = p.helperImage(ctx, pf.engine); err != nil {
		return err
	}

	run := randomHex(6)
	p.mu.Lock()
	p.checks[run] = true
	p.mu.Unlock()
	set := p.objects(workload{run: run})
	defer func() {
		if rerr := p.remove(ctx, set); rerr != nil {
			err = errors.Join(err, rerr)
		}
		p.mu.Lock()
		delete(p.checks, run)
		p.mu.Unlock()
	}()

	canaries, err := p.canaries(ctx, set, pf)
	if err != nil {
		return err
	}
	before, err := p.controls(ctx, canaries, pf, true)
	if err != nil {
		return err
	}

	// The objects of a workload, as Prepare makes them.
	// The files volume is tried also where the launch will mount nothing.
	box := &sandbox{set: set, mode: pf.mode, files: true}
	w := plan{image: pf.helper, argv: []string{binaryPath, "hold"}, ports: []uint16{80}}
	w.runsAs = helperUser
	w.user = helperUser
	if err := p.build(ctx, pf, box, w, []byte("preflight")); err != nil {
		return err
	}
	v, offline, err := p.readBack(ctx, box, unstarted)
	if err != nil {
		return err
	}
	if err := v.refuse(pf.engine.String()); err != nil {
		return err
	}
	pf.noNetwork = offline
	p.configured(pf.findings, pf.engine, pf.mode)

	pf.prohibited = slices.Concat(sandboxTargets(pf.hostAddress), hostTargets(pf.hostAddress), canaries.targets)
	shared := p.hardened(pf.limits)
	shared.NetworkMode = "container:" + box.holderID
	sandboxed, err := p.tryFrom(ctx, box, probeRun{set: set, helper: pf.helper, host: shared, box: box}, pf.prohibited, w.ports)
	if err != nil {
		return err
	}
	after, err := p.controls(ctx, canaries, pf, false)
	if err != nil {
		return err
	}
	pf.control = slices.Concat(before, after)
	pf.findings.probed(sandboxed.Judge(pf.control))

	if pf.mode == noNetwork {
		return nil
	}
	// The relay reaches the gateway from the uplink.
	gateway := probe.Input{Required: []probe.Target{{
		Name: "gateway", Kind: probe.TCP, Address: p.gateway.Address.String(), Guarantee: isolation.GatewayReachable,
	}}}
	ordinary := hostConfig{NetworkMode: p.uplink, RestartPolicy: restartPolicy{Name: "no"}}
	out, err := p.runProbe(ctx, probeRun{set: set, helper: pf.helper, host: ordinary}, gateway)
	if err != nil {
		return err
	}
	pf.findings.probed(out)
	return nil
}

// tryFrom probes from the namespace of a preflight's objects. With a relay it
// waits until that answers.
func (p *Platform) tryFrom(ctx context.Context, s *sandbox, r probeRun, prohibited []probe.Target, ports []uint16,
) (probe.Output, error) {
	if s.mode == noNetwork {
		return p.runProbe(ctx, r, probe.Input{Prohibited: prohibited})
	}
	inside := probe.Input{Required: relayTargets(s.relayIP, ports, true), Prohibited: prohibited}
	return p.probeUntil(ctx, s, r, inside, func(out probe.Output) bool {
		for i := range out.Results {
			if out.Results[i].Required && out.Results[i].Outcome != probe.Reached {
				return false
			}
		}
		return true
	})
}

// probeUntil probes until done accepts the output or the ready timeout has
// passed, and returns the last output. It starts a relay again that lost its
// interface.
func (p *Platform) probeUntil(ctx context.Context, s *sandbox, r probeRun, in probe.Input,
	done func(probe.Output) bool,
) (probe.Output, error) {
	deadline := p.clock.Now().Add(p.readyTimeout)
	var earlier probe.Output
	for {
		if err := p.relayAlive(ctx, s); err != nil {
			return probe.Output{}, err
		}
		if err := p.pipeAlive(ctx, s); err != nil {
			return probe.Output{}, err
		}
		out, err := p.runProbe(ctx, r, in)
		if err == nil {
			keepReached(&out, earlier)
			earlier = out
		}
		if err != nil || done(out) || !p.clock.Now().Before(deadline) {
			return out, err
		}
		if err := p.pause(ctx); err != nil {
			return out, err
		}
	}
}

// canaries are listeners that a workload must not reach, each on a network
// from which the control reaches it.
type canaries struct {
	set     objectSet
	helper  string
	limits  limits
	outside string // an ordinary network
	near    string // an isolated network, like another workload's
	targets []probe.Target
	// onOutside and onNear are the targets that each control can reach.
	onOutside, onNear []probe.Target
}

func canaryTargets(name string, address netip.Addr, tcp, udp isolation.Guarantee) []probe.Target {
	return []probe.Target{
		{Name: name + "-tcp", Kind: probe.TCP, Address: netip.AddrPortFrom(address, 80).String(), Guarantee: tcp},
		{Name: name + "-udp", Kind: probe.DNS, Address: netip.AddrPortFrom(address, 53).String(), Guarantee: udp},
	}
}

func (p *Platform) canaries(ctx context.Context, set objectSet, pf *preflight) (*canaries, error) {
	c := &canaries{set: set, helper: pf.helper, limits: pf.limits, outside: set.name("outside"), near: set.name("near")}

	// IPv6 is tried; an engine that cannot have it gives no evidence for it.
	var random [5]byte
	copy(random[:], randomHex(5))
	six := netip.PrefixFrom(netip.AddrFrom16([16]byte{0xfd, random[0], random[1], random[2], random[3], random[4]}), 64)
	outside := networkCreate{
		Name: c.outside, Driver: "bridge", EnableIPv6: true, Labels: set.labels,
		IPAM: ipam{Config: []ipamConfig{{Subnet: six.String()}}},
	}
	outsideID, subnet, err := p.createNetwork(ctx, outside, netip.Prefix{})
	hasSix := err == nil
	if !hasSix {
		if ctx.Err() != nil {
			return nil, err
		}
		outside.EnableIPv6, outside.IPAM = false, ipam{}
		if outsideID, subnet, err = p.createNetwork(ctx, outside, netip.Prefix{}); err != nil {
			return nil, err
		}
	}
	// Without an interface, a probe of the host takes an address of the
	// preflight's own network, which is there also where the uplink names none.
	if pf.mode != viaRelay {
		n, err := p.inspectNetwork(ctx, outsideID)
		if err != nil {
			return nil, err
		}
		pf.hostNetwork, pf.hostAddress = c.outside, gatewayOf(n)
		if !pf.hostAddress.IsValid() {
			pf.findings.add(isolation.NoHost, isolation.Unknown, isolation.ByProbe,
				"the engine reports no address of its host on the preflight's network, so none was tried")
		}
	}
	_, near, err := p.createNetwork(ctx, networkCreate{
		Name: c.near, Driver: "bridge", Internal: true, Options: isolatedOptions(), Labels: set.labels,
	}, netip.Prefix{})
	if err != nil {
		return nil, err
	}

	four := host(subnet, 2)
	if err := p.canary(ctx, c, "canary", c.outside, four, endpointIPAM{IPv4Address: four.String()}); err != nil {
		return nil, err
	}
	c.onOutside = canaryTargets("outside", four, isolation.NoDirectTCP4, isolation.NoDirectUDP)
	c.onOutside = append(c.onOutside,
		probe.Target{
			Name: "outside-dns", Kind: probe.DNS, Address: netip.AddrPortFrom(four, 53).String(),
			Query: "other.invalid", Guarantee: isolation.NoForeignDNS,
		},
		probe.Target{Name: "route-outside-host", Kind: probe.Route, Address: host(subnet, 1).String(), Guarantee: isolation.NoHost},
	)
	if hasSix {
		address := host(six, 3)
		err := p.canary(ctx, c, "canary6", c.outside, address,
			endpointIPAM{IPv4Address: host(subnet, 3).String(), IPv6Address: address.String()})
		if err != nil {
			return nil, err
		}
		c.onOutside = append(c.onOutside,
			canaryTargets("outside-ipv6", address, isolation.NoDirectIPv6, isolation.NoDirectIPv6)...)
	}
	other := host(near, 2)
	if err := p.canary(ctx, c, "neighbor", c.near, other, endpointIPAM{IPv4Address: other.String()}); err != nil {
		return nil, err
	}
	c.onNear = canaryTargets("neighbor", other, isolation.NoNeighbours, isolation.NoNeighbours)
	// A socket tied to an interface needs no route, so these are tried too.
	c.onNear = append(c.onNear, boundTarget("neighbor", other, 53, isolation.NoNeighbours))
	c.onOutside = append(c.onOutside, boundTarget("outside", four, 53, isolation.NoDirectUDP))
	c.targets = append(append(c.targets, c.onOutside...), c.onNear...)
	if pf.mode != viaRelay {
		// Nothing but the loopback may be there at all.
		c.targets = append(c.targets, interfaceTarget())
		c.onOutside = append(c.onOutside, interfaceTarget())
	}
	c.onOutside = append(c.onOutside, fixedTargets(pf.hostAddress)...)
	return c, nil
}

// canary starts a relay that listens and leads nowhere.
func (p *Platform) canary(ctx context.Context, c *canaries, role, network string, listen netip.Addr, at endpointIPAM) error {
	document, err := bootstrap.RelayConfig{Listen: listen, Ports: []uint16{80}, DNS: true, Gateway: "127.0.0.1:1"}.Marshal()
	if err != nil {
		return fmt.Errorf("docker: canary configuration: %w", err)
	}
	hc := p.hardened(c.limits)
	hc.NetworkMode = network
	hc.Sysctls = relaySysctls()
	id, err := p.createContainer(ctx, c.set, role, containerCreate{
		Image: c.helper, Entrypoint: []string{binaryPath, "relay"}, User: helperUser, HostConfig: hc,
		NetworkingConfig: &networkingConfig{EndpointsConfig: map[string]endpointConfig{network: {IPAMConfig: &at}}},
	})
	if err != nil {
		return err
	}
	dir := strings.TrimPrefix(bootstrap.DefaultConfigDir, "/") + "/"
	err = p.api.upload(ctx, http.MethodPut, "/containers/"+id+"/archive", url.Values{"path": {"/"}},
		func(w *tar.Writer) error {
			for name, content := range map[string][]byte{
				bootstrap.RelayConfigFile: document, bootstrap.RootsFile: p.gateway.RootsPEM,
				bootstrap.TokenFile: []byte("canary"),
			} {
				if err := tarFile(w, dir+name, 0o444, content); err != nil {
					return err
				}
			}
			return nil
		})
	if err != nil {
		return err
	}
	return p.startContainer(ctx, id)
}

// controls reaches the prohibited targets from ordinary containers with the
// default capabilities, a new one for each run: what an earlier run resolved
// would be known to it. Vsock sockets are refused to an ordinary container, so
// their control runs without a seccomp filter and without a network. With ready
// it waits until the IPv4 canaries answer.
func (p *Platform) controls(ctx context.Context, c *canaries, pf *preflight, ready bool) ([]probe.Observation, error) {
	var all []probe.Observation
	type control struct {
		host    hostConfig
		targets []probe.Target
	}
	ordinary := func(network string) hostConfig {
		return hostConfig{NetworkMode: network, RestartPolicy: restartPolicy{Name: "no"}}
	}
	unfiltered := p.hardened(c.limits)
	unfiltered.NetworkMode = "none"
	unfiltered.SecurityOpt = []string{"no-new-privileges", "seccomp=unconfined"}
	runs := []control{
		{ordinary(c.outside), c.onOutside},
		{ordinary(c.near), c.onNear},
		{unfiltered, []probe.Target{vsockTarget()}},
	}
	// The host's address on the uplink stays, so that the probes of each
	// workload can try it too.
	if pf.hostAddress.IsValid() {
		runs = append(runs, control{ordinary(pf.hostNetwork), []probe.Target{
			boundTarget("host", pf.hostAddress, 9, isolation.NoHost),
		}})
	}
	for i := range runs {
		control := &runs[i]
		r := probeRun{set: c.set, helper: c.helper, host: control.host}
		// The control runs them as prohibited targets without a control of
		// their own: only what was observed counts.
		in := probe.Input{Prohibited: control.targets}
		deadline := p.clock.Now().Add(p.readyTimeout)
		for {
			out, err := p.runProbe(ctx, r, in)
			if err != nil {
				return nil, err
			}
			waiting := false
			for i := range out.Results {
				name := out.Results[i].Target.Name
				listens := name == "outside-tcp" || name == "outside-udp" || name == "neighbor-tcp" || name == "neighbor-udp"
				waiting = waiting || (listens && out.Results[i].Outcome != probe.Reached)
			}
			if !ready || !waiting || !p.clock.Now().Before(deadline) {
				all = append(all, out.Observations()...)
				break
			}
			if err := p.pause(ctx); err != nil {
				return nil, err
			}
		}
	}
	return all, nil
}
