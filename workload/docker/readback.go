package docker

import (
	"context"
	"maps"
	"path"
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
// asked for. It returns the violations, and whether what it read has no way to
// a network; an error means that it could not look.
func (p *Platform) readBack(ctx context.Context, s *sandbox, at phase) (violations, bool, error) {
	var v violations
	switch s.mode {
	case viaRelay:
		network, err := p.inspectNetwork(ctx, s.networkID)
		if err != nil {
			return nil, false, err
		}
		relay, err := p.inspect(ctx, s.relayID)
		if err != nil {
			return nil, false, err
		}
		p.checkNetwork(&v, s, network)
		p.checkRelay(&v, s, relay)
	case viaSocket:
		relay, err := p.inspect(ctx, s.relayID)
		if err != nil {
			return nil, false, err
		}
		pipe, err := p.inspect(ctx, s.pipeID)
		if err != nil {
			return nil, false, err
		}
		p.checkSocketRelay(&v, s, relay)
		p.checkPipe(&v, s, pipe)
	case noNetwork:
	}
	holder, err := p.inspect(ctx, s.holderID)
	if err != nil {
		return nil, false, err
	}
	work, err := p.inspect(ctx, s.workloadID)
	if err != nil {
		return nil, false, err
	}
	p.checkHolder(&v, s, holder)
	p.checkWorkload(&v, s, work)
	if at == unstarted {
		v.add(work.State.Status == "created" && work.State.Pid == 0, isolation.VerifiedFirst,
			"the workload's container has or had a process")
	}
	// A workload with a pipe reaches the gateway, although it has no
	// interface.
	return v, s.mode != viaSocket && reachesNothing(s, holder, work), nil
}

// onlyLoopback reports whether a container in network mode none has nothing
// attached. The engine refuses to attach a network to one, but not after
// "none" was disconnected, and NetworkMode says none also then.
func onlyLoopback(c containerInspect) bool {
	return c.HostConfig.NetworkMode == "none" && slices.Equal(networks(c), []string{"none"})
}

// reachesNothing reports whether the holder has only the loopback and the
// workload is in its namespace with nothing of its own.
func reachesNothing(s *sandbox, holder, work containerInspect) bool {
	return onlyLoopback(holder) && work.HostConfig.NetworkMode == "container:"+s.holderID && len(networks(work)) == 0
}

func (p *Platform) checkNetwork(v *violations, s *sandbox, n networkInspect) {
	v.add(n.Driver == "bridge", isolation.NoHost, "the workload's network is not a bridge network")
	v.add(n.Internal, isolation.NoDirectTCP4, "the workload's network is not internal")
	v.add(!n.EnableIPv6, isolation.NoDirectIPv6, "the workload's network has IPv6")
	for option, value := range isolatedOptions() {
		v.add(n.Options[option] == value, isolation.NoHost, "the workload's network is not in isolated gateway mode")
	}
	for option := range n.Options {
		_, ours := isolatedOptions()[option]
		v.add(ours || option == "com.docker.network.driver.mtu", isolation.NoHost,
			"the workload's network has an option that the platform does not know")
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

// maskedPaths are paths that Docker hides from a container, among others.
func maskedPaths() []string { return []string{"/proc/kcore", "/proc/keys", "/sys/firmware"} }

// readonlyPaths are paths that Docker gives a container read-only, among
// others.
func readonlyPaths() []string { return []string{"/proc/sys", "/proc/sysrq-trigger"} }

func hasAll(have, want []string) bool {
	return !slices.ContainsFunc(want, func(w string) bool { return !slices.Contains(have, w) })
}

// checkContainer is what every container of a workload must be.
func (p *Platform) checkContainer(v *violations, s *sandbox, role, user string, c containerInspect) {
	h := c.HostConfig
	v.add(len(h.others) == 0, isolation.NoHost,
		"the "+role+" has settings that the platform does not know: "+clean(strings.Join(h.others, ", ")))
	v.add(h.Runtime == "" || h.Runtime == "runc" || h.Runtime == "io.containerd.runc.v2", isolation.NoHost,
		"the "+role+" has another runtime than runc")
	v.add(hasAll(h.MaskedPaths, maskedPaths()) && hasAll(h.ReadonlyPaths, readonlyPaths()), isolation.NoHost,
		"the "+role+" has paths of the kernel unprotected")
	v.add(len(h.GroupAdd) == 0, isolation.NoHost, "the "+role+" has added groups")
	v.add(len(h.Tmpfs) == 0, isolation.NoHost, "the "+role+" has mounts")
	v.add(c.Config.User == user, isolation.NoHost, "the "+role+" runs as another user")
	var processes int64
	if h.PidsLimit != nil {
		processes = max(*h.PidsLimit, 0)
	}
	v.add(processes == s.limits.processes, isolation.NoHost, "the "+role+" has another limit on processes")
	want := p.logConfig()
	logs := h.LogConfig != nil && h.LogConfig.Type == want.Type
	for name, value := range want.Config {
		logs = logs && h.LogConfig.Config[name] == value
	}
	v.add(logs, isolation.NoHost, "the "+role+" keeps its output otherwise")
	v.add(!h.Privileged, isolation.NoRawSockets, "the "+role+" is privileged")
	v.add(len(h.CapAdd) == 0, isolation.NoRawSockets, "the "+role+" has added capabilities")
	v.add(slices.ContainsFunc(h.CapDrop, func(s string) bool { return strings.EqualFold(s, "ALL") }),
		isolation.NoRawSockets, "the "+role+" has not dropped all capabilities")
	noNewPrivileges, profile := false, false
	for _, o := range h.SecurityOpt {
		switch o {
		case "no-new-privileges", "no-new-privileges:true", "no-new-privileges=true":
			noNewPrivileges = true
		case "seccomp=" + p.seccomp:
			profile = true
		default:
			// seccomp=..., apparmor=..., label=..., systempaths=...
			v.add(false, isolation.NoVsock, "the "+role+" has another security option")
		}
	}
	v.add(noNewPrivileges, isolation.FixedNetwork, "the "+role+" can gain privileges")
	v.add(profile, isolation.NoVsock, "the "+role+" does not have the platform's seccomp profile")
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
		v.add(m.Type == "volume", isolation.NoHost, "the "+role+" mounts something of the host")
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
	p.checkContainer(v, s, "relay", helperUser, c)
	v.add(maps.Equal(c.HostConfig.Sysctls, relaySysctls()), isolation.NoRouting,
		"the relay may forward packets, or has other kernel settings")
	v.add(c.HostConfig.Memory == 0, isolation.FailsClosed, "the relay has a memory limit")
	v.add(c.State.Running, isolation.FailsClosed, "the relay does not run")
	want := []string{p.uplink, s.network}
	slices.Sort(want)
	v.add(slices.Equal(networks(c), want), isolation.ArrivalIdentity, "the relay is on other networks than its two")
	v.add(len(c.Mounts) == 1 && c.Mounts[0].Name == s.relayVolume && !c.Mounts[0].RW &&
		c.Mounts[0].Destination == bootstrap.DefaultConfigDir,
		isolation.ArrivalIdentity, "the relay has other mounts than its configuration")
}

// mounted reports whether a container has the volume at the path, writable or
// not as asked for.
func mounted(c containerInspect, volume, at string, writable bool) bool {
	return slices.ContainsFunc(c.Mounts, func(m mountPoint) bool {
		return m.Name == volume && m.Destination == at && m.RW == writable
	})
}

// checkSocketRelay checks the relay of [WithSocketRelay].
func (p *Platform) checkSocketRelay(v *violations, s *sandbox, c containerInspect) {
	p.checkContainer(v, s, "relay", helperUser, c)
	v.add(len(c.HostConfig.Sysctls) == 0, isolation.NoRouting, "the relay has kernel settings")
	v.add(c.HostConfig.Memory == 0, isolation.FailsClosed, "the relay has a memory limit")
	v.add(c.State.Running, isolation.FailsClosed, "the relay does not run")
	v.add(c.HostConfig.NetworkMode == "container:"+s.holderID && len(networks(c)) == 0, isolation.ArrivalIdentity,
		"the relay is not in the holder's network namespace")
	v.add(len(c.Mounts) == 2 && mounted(c, s.relayVolume, bootstrap.DefaultConfigDir, false) &&
		mounted(c, s.socketVolume, socketDir, false),
		isolation.ArrivalIdentity, "the relay has other mounts than its configuration and the socket")
}

// checkPipe checks the pipe of [WithSocketRelay].
func (p *Platform) checkPipe(v *violations, s *sandbox, c containerInspect) {
	p.checkContainer(v, s, "pipe", helperUser, c)
	v.add(maps.Equal(c.HostConfig.Sysctls, pipeSysctls()), isolation.NoRouting, "the pipe has other kernel settings")
	v.add(c.HostConfig.Memory == s.limits.pipe, isolation.FailsClosed, "the pipe has another memory limit")
	v.add(c.Config.StopTimeout != nil && *c.Config.StopTimeout == pipeStopTimeout, isolation.FailsClosed,
		"the pipe has another stop timeout")
	v.add(c.State.Running, isolation.FailsClosed, "the pipe does not run")
	v.add(slices.Equal(networks(c), []string{p.uplink}), isolation.ArrivalIdentity,
		"the pipe is on another network than the uplink")
	v.add(len(c.Mounts) == 1 && mounted(c, s.socketVolume, socketDir, true), isolation.ArrivalIdentity,
		"the pipe has other mounts than the directory of the socket")
}

func (p *Platform) checkHolder(v *violations, s *sandbox, c containerInspect) {
	p.checkContainer(v, s, "holder", helperUser, c)
	// The one setting that [WithSocketRelay] needs, and none otherwise.
	var sysctls map[string]string
	if s.mode == viaSocket {
		sysctls = holderSysctls()
	}
	v.add(maps.Equal(c.HostConfig.Sysctls, sysctls), isolation.NoRouting, "the holder has other kernel settings")
	v.add(slices.Equal(c.HostConfig.DNSSearch, []string{"."}), isolation.NoForeignDNS,
		"the holder has search domains")
	v.add(c.State.Running, isolation.FailsClosed, "the holder does not run")
	dns := loopbackDNS
	if s.mode == viaRelay {
		dns = s.relayIP.String()
		v.add(slices.Equal(networks(c), []string{s.network}), isolation.FixedNetwork,
			"the holder is on another network than the workload's")
	} else {
		v.add(onlyLoopback(c), isolation.FixedNetwork, "the holder is not without a network")
	}
	v.add(slices.Equal(c.HostConfig.DNS, []string{dns}), isolation.NoForeignDNS,
		"the holder has another DNS server")
	v.add(len(c.Mounts) == 0, isolation.NoHost, "the holder has mounts")
}

func (p *Platform) checkWorkload(v *violations, s *sandbox, c containerInspect) {
	p.checkContainer(v, s, "workload", s.user, c)
	v.add(len(c.HostConfig.Sysctls) == 0, isolation.NoRouting, "the workload has kernel settings")
	v.add(c.HostConfig.Memory == s.limits.memory, isolation.NoHost, "the workload has another memory limit")
	v.add(c.HostConfig.NetworkMode == "container:"+s.holderID, isolation.FixedNetwork,
		"the workload is not in the holder's network namespace")
	v.add(c.Image == s.image, isolation.VerifiedFirst, "the workload has another image")
	if s.mode != viaRelay {
		v.add(len(networks(c)) == 0, isolation.FixedNetwork, "the workload has a network of its own")
	}
	for _, m := range c.Mounts {
		if m.Type != "volume" {
			continue // refused above
		}
		// The engine cleans the path of a volume that the image declares.
		at := path.Clean(m.Destination)
		injected := slices.ContainsFunc(s.mounts, func(x mount) bool { return x.Target == at })
		if injected {
			v.add(m.Name == s.filesVolume && !m.RW, isolation.NoHost, "an injected file is from elsewhere")
			continue
		}
		declared := false
		for volume := range s.volumes {
			declared = declared || path.Clean(volume) == at
		}
		own := []string{s.filesVolume, s.relayVolume, s.socketVolume}
		v.add(declared && !slices.Contains(own, m.Name), isolation.NoHost,
			"the workload has a mount that nobody asked for")
	}
}

// hostGap is why network.no_host is never enforced. A bound probe shows that
// the host answers; its silence is evidence only together with a setting of
// the host that the platform does not read, and broadcasts are not probed.
const hostGap = "not shown: this platform does not read rp_filter of the engine's host, which decides " +
	"whether broadcast and multicast datagrams of the workload arrive at it"

// configured adds what the configuration, read back without violations, shows.
func (p *Platform) configured(f findings, e engine, mode netMode) {
	switch mode {
	case noNetwork:
		configuredNoNetwork(f)
	case viaSocket:
		configuredSocketRelay(f)
	case viaRelay:
		p.configuredRelay(f, e)
	}
	f.config(isolation.NoRawSockets, "read back: all capabilities dropped, none added")
	// The engine has seccomp: a preflight refuses one without.
	if p.sockets32 {
		f.add(isolation.NoVsock, isolation.Partial, isolation.ByConfig,
			"32-bit sockets are allowed, and with them a vsock socket through socketcall (With32BitSockets)")
	} else {
		f.config(isolation.NoVsock, "read back: the platform's seccomp profile allows no vsock socket and no socketcall")
	}
	f.config(isolation.VerifiedFirst, "read back: the container of the workload has no process yet")
}

// configuredNoNetwork is what network mode none shows. Without an interface
// there is no link for a datagram of any kind, so that nothing of the host's
// settings decides about network.no_host.
func configuredNoNetwork(f findings) {
	for _, g := range []isolation.Guarantee{
		isolation.NoDirectTCP4, isolation.NoDirectIPv6, isolation.NoDirectUDP,
		isolation.NoMetadata, isolation.NoHost, isolation.NoNeighbours,
	} {
		f.config(g, "read back: network mode none, with no network attached")
	}
	f.config(isolation.NoForeignDNS, "read back: no network attached, and the only resolver is on the loopback")
	f.config(isolation.FixedNetwork,
		"read back: no capability to change the shared network namespace, and no network attached")
	f.config(isolation.FailsClosed, "read back: no route, no restart policy")
}

// configuredSocketRelay is what the objects of [WithSocketRelay] show. The
// workload's namespace is the one of a workload without a network, with a
// relay in it.
func configuredSocketRelay(f findings) {
	configuredNoNetwork(f)
	f.config(isolation.NoRouting, "read back: no interface to forward from or to")
	f.config(isolation.ArrivalIdentity,
		"read back: one relay, with its own token, for one workload in one namespace, and a socket of its own")
}

// configuredRelay is what the objects of a workload with a relay show.
func (p *Platform) configuredRelay(f findings, e engine) {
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
	f.add(isolation.NoHost, isolation.Partial, isolation.ByConfig, hostGap)
	f.config(isolation.NoRouting, "read back: forwarding is off in the relay")
	f.config(isolation.FixedNetwork, "read back: no capability to change the shared network namespace")
	f.config(isolation.ArrivalIdentity, "read back: one relay, with its own token, for one workload on one network")
	f.config(isolation.FailsClosed, "read back: no other route, no restart policy")
}
