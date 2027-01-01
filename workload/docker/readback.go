package docker

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// violations are the ways in which what the engine holds differs from what the
// platform asked for. They refuse whatever a profile waives: a waiver accepts
// that an engine cannot give a guarantee, not that something else changed the
// objects.
type violations []isolation.Problem

func (v *violations) add(ok bool, g isolation.Guarantee, reason string) {
	if ok {
		return
	}
	*v = append(*v, isolation.Problem{
		Guarantee: g, Reason: reason,
		Remedy: "let only the platform create and change the objects of a workload",
	})
}

func (v violations) refuse(platform string) error {
	if len(v) == 0 {
		return nil
	}
	return &isolation.RefusedError{Platform: platform, Problems: v}
}

// phase is where a workload is when it is read back.
type phase int

const (
	unstarted phase = iota // its process must not exist
	running                // it may run or have ended
)

// readBack reads every object of a workload and compares it with what was
// asked for. It returns the violations; an error means that it could not look.
func (p *Platform) readBack(ctx context.Context, s *sandbox, at phase) (violations, error) {
	network, err := p.inspectNetwork(ctx, s.networkID)
	if err != nil {
		return nil, err
	}
	relay, err := p.inspect(ctx, s.relayID)
	if err != nil {
		return nil, err
	}
	holder, err := p.inspect(ctx, s.holderID)
	if err != nil {
		return nil, err
	}
	work, err := p.inspect(ctx, s.workloadID)
	if err != nil {
		return nil, err
	}
	var v violations
	p.checkNetwork(&v, s, network)
	p.checkRelay(&v, s, relay)
	p.checkHolder(&v, s, holder)
	p.checkWorkload(&v, s, work)
	if at == unstarted {
		v.add(work.State.Status == "created" && work.State.Pid == 0, isolation.VerifiedFirst,
			"the workload's container has or had a process")
	}
	return v, nil
}

func (p *Platform) checkNetwork(v *violations, s *sandbox, n networkInspect) {
	v.add(n.Driver == "bridge", isolation.NoHost, "the workload's network is not a bridge network")
	v.add(n.Internal, isolation.NoDirectTCP4, "the workload's network is not internal")
	v.add(!n.EnableIPv6, isolation.NoDirectIPv6, "the workload's network has IPv6")
	for option, value := range isolatedOptions() {
		v.add(n.Options[option] == value, isolation.NoHost, "the workload's network is not in isolated gateway mode")
	}
	v.add(len(n.IPAM.Config) == 1 && n.IPAM.Config[0].Subnet == s.subnet.String(), isolation.NoNeighbours,
		"the workload's network has another subnet")
	for _, c := range n.IPAM.Config {
		v.add(c.Gateway == "", isolation.NoHost, "the workload's network has an address of the host")
	}
	for id := range n.Containers {
		v.add(id == s.relayID || id == s.holderID, isolation.NoNeighbours,
			"another container is on the workload's network")
	}
}

// checkContainer is what every container of a workload must be.
func checkContainer(v *violations, role string, c containerInspect) {
	h := c.HostConfig
	v.add(!h.Privileged, isolation.NoRawSockets, "the "+role+" is privileged")
	v.add(len(h.CapAdd) == 0, isolation.NoRawSockets, "the "+role+" has added capabilities")
	v.add(slices.ContainsFunc(h.CapDrop, func(s string) bool { return strings.EqualFold(s, "ALL") }),
		isolation.NoRawSockets, "the "+role+" has not dropped all capabilities")
	noNewPrivileges := false
	for _, o := range h.SecurityOpt {
		switch o {
		case "no-new-privileges", "no-new-privileges:true", "no-new-privileges=true":
			noNewPrivileges = true
		default:
			// seccomp=..., apparmor=..., label=..., systempaths=...
			v.add(false, isolation.NoVsock, "the "+role+" has another security option")
		}
	}
	v.add(noNewPrivileges, isolation.FixedNetwork, "the "+role+" can gain privileges")
	v.add(c.AppArmorProfile != "unconfined", isolation.NoVsock, "the "+role+" is not confined by AppArmor")
	v.add(h.PidMode == "", isolation.NoHost, "the "+role+" shares a process namespace")
	v.add(h.IpcMode != "host" && !strings.HasPrefix(h.IpcMode, "container:"), isolation.NoHost,
		"the "+role+" shares an IPC namespace")
	v.add(h.UTSMode == "", isolation.NoHost, "the "+role+" shares a UTS namespace")
	v.add(h.UsernsMode == "", isolation.NoHost, "the "+role+" has another user namespace setting")
	v.add(h.CgroupnsMode != "host", isolation.NoHost, "the "+role+" shares the cgroup namespace")
	v.add(len(h.Devices) == 0 && len(h.DeviceRequests) == 0 && len(h.DeviceCgroupRules) == 0, isolation.NoHost,
		"the "+role+" has devices")
	v.add(len(h.Binds) == 0 && len(h.VolumesFrom) == 0, isolation.NoHost, "the "+role+" has mounts of the host")
	for _, m := range c.Mounts {
		v.add(m.Type == "volume" || m.Type == "tmpfs", isolation.NoHost, "the "+role+" mounts something of the host")
	}
	v.add(len(h.PortBindings) == 0 && !h.PublishAllPorts, isolation.NoHost, "the "+role+" publishes ports")
	v.add(len(h.ExtraHosts) == 0 && len(h.Links) == 0, isolation.NoForeignDNS, "the "+role+" has extra hosts")
	v.add(h.RestartPolicy.Name == "" || h.RestartPolicy.Name == "no", isolation.FailsClosed,
		"the "+role+" has a restart policy")
	v.add(!h.AutoRemove, isolation.FailsClosed, "the "+role+" is removed on its own")
}

func networks(c containerInspect) []string {
	return slices.Sorted(maps.Keys(c.NetworkSettings.Networks))
}

func (p *Platform) checkRelay(v *violations, s *sandbox, c containerInspect) {
	checkContainer(v, "relay", c)
	for name, value := range relaySysctls() {
		v.add(c.HostConfig.Sysctls[name] == value, isolation.NoRouting, "the relay may forward packets")
	}
	v.add(c.State.Running, isolation.FailsClosed, "the relay does not run")
	want := []string{p.uplink, s.network}
	slices.Sort(want)
	v.add(slices.Equal(networks(c), want), isolation.ArrivalIdentity, "the relay is on other networks than its two")
	v.add(len(c.Mounts) == 1 && c.Mounts[0].Name == s.relayVolume && !c.Mounts[0].RW &&
		c.Mounts[0].Destination == bootstrap.DefaultConfigDir,
		isolation.ArrivalIdentity, "the relay has other mounts than its configuration")
}

func (p *Platform) checkHolder(v *violations, s *sandbox, c containerInspect) {
	checkContainer(v, "holder", c)
	v.add(c.State.Running, isolation.FailsClosed, "the holder does not run")
	v.add(slices.Equal(networks(c), []string{s.network}), isolation.FixedNetwork,
		"the holder is on another network than the workload's")
	v.add(slices.Equal(c.HostConfig.DNS, []string{s.relayIP.String()}), isolation.NoForeignDNS,
		"the holder has another DNS server")
	v.add(len(c.Mounts) == 0, isolation.NoHost, "the holder has mounts")
}

func (p *Platform) checkWorkload(v *violations, s *sandbox, c containerInspect) {
	checkContainer(v, "workload", c)
	v.add(c.HostConfig.NetworkMode == "container:"+s.holderID, isolation.FixedNetwork,
		"the workload is not in the holder's network namespace")
	v.add(c.Image == s.image, isolation.VerifiedFirst, "the workload has another image")
	for _, m := range c.Mounts {
		if m.Type != "volume" {
			continue // refused above
		}
		injected := slices.ContainsFunc(s.mounts, func(x mount) bool { return x.Target == m.Destination })
		if injected {
			v.add(m.Name == s.filesVolume && !m.RW, isolation.NoHost, "an injected file is from elsewhere")
			continue
		}
		_, declared := s.volumes[m.Destination]
		v.add(declared && m.Name != s.filesVolume && m.Name != s.relayVolume, isolation.NoHost,
			"the workload has a mount that nobody asked for")
	}
}

// configured adds what the configuration, read back without violations, shows.
func (p *Platform) configured(f findings, e engine) {
	const isolated = "read back: internal bridge network in isolated gateway mode, without IPv6"
	network := []isolation.Guarantee{
		isolation.NoDirectTCP4, isolation.NoDirectIPv6, isolation.NoDirectUDP,
		isolation.NoMetadata, isolation.NoHost, isolation.NoNeighbours,
	}
	for _, g := range network {
		// Older engines accept the option and ignore it.
		if !e.versionKnown || !e.version.atLeast(p.minimum) {
			f.add(g, isolation.Missing, isolation.ByVersion, "the engine is older than "+p.minimum.String())
			continue
		}
		f.config(g, isolated)
	}
	f.config(isolation.NoForeignDNS, "read back: the relay is the only DNS server, on an internal network")
	f.config(isolation.NoRawSockets, "read back: all capabilities dropped, none added")
	switch {
	case !e.seccomp:
		f.add(isolation.NoVsock, isolation.Missing, isolation.ByConfig, "the engine has no built-in seccomp profile")
	case e.vm && (!e.versionKnown || !e.version.atLeast(p.minimumVM)):
		f.add(isolation.NoVsock, isolation.Partial, isolation.ByVersion,
			"an engine in a virtual machine needs "+p.minimumVM.String()+" to block the 32-bit system call")
	default:
		detail := "read back: the built-in seccomp profile of the engine applies"
		if !e.versionKnown || !e.version.atLeast(version{major: 29, minor: 8}) {
			detail += "; before 29.8.0 it does not cover the 32-bit system call"
		}
		f.config(isolation.NoVsock, detail)
	}
	f.config(isolation.NoRouting, "read back: forwarding is off in the relay")
	f.config(isolation.FixedNetwork, "read back: no capability to change the shared network namespace")
	f.config(isolation.ArrivalIdentity, "read back: one relay, with its own token, for one workload on one network")
	f.config(isolation.VerifiedFirst, "read back: the container of the workload has no process yet")
	f.config(isolation.FailsClosed, "read back: no other route, no restart policy")
}
