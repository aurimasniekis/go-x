package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// helperUser runs the relay and the holder.
const helperUser = "65532:65532"

// logDriver is set on every container, so that the output stays on the
// engine, is bounded, and can be read whatever the engine's default is.
const logDriver = "json-file"

// netMode is what a workload reaches over. The method that made an instance or
// a preflight says it; it is never derived from what is missing.
type netMode uint8

const (
	viaRelay  netMode = iota + 1 // the gateway, through a relay on a network of its own
	noNetwork                    // nothing: network mode none
	viaSocket                    // the gateway, through a relay on the loopback and a pipe
)

// loopbackDNS is the resolver of a workload without an interface. Without a
// network nothing listens there; with [WithSocketRelay] the relay does.
// Without it the engine gives the container the resolver of its host.
const loopbackDNS = "127.0.0.1"

// loopback is where the relay of [WithSocketRelay] listens.
func loopback() netip.Addr { return netip.AddrFrom4([4]byte{127, 0, 0, 1}) }

// The pipe of [WithSocketRelay] and the volume that holds its socket.
const (
	socketDir  = "/run/pipe" // where the pipe and the relay mount the volume
	socketPath = socketDir + "/gateway.sock"
	// helperID is the user and the group of helperUser.
	helperID = 65532
	// pipeMemory bounds the memory of a pipe. What one connection that moves
	// nothing can hold of it, calculated: pipeBuffer to receive from the
	// gateway and pipeBuffer to send to it, the send buffer of the Unix socket
	// (net.core.wmem_default of the engine's host, 208 KiB on Linux, and a
	// little above it), and about 64 KiB of the process: about 800 KiB, so
	// about 400 MiB for pipeConnections. Measured, downloads only, on Engine
	// 28.0.4: 511 stalled ones held 260 MiB, about 521 KiB each, of which
	// 244 KiB in TCP sockets.
	pipeMemory = 512 << 20
	// pipeConnections is the most connections that a pipe carries at once; it
	// closes further ones.
	pipeConnections = 512
	// pipeBuffer is the most that the kernel lets a TCP socket of a pipe hold
	// in each direction, its own overhead included.
	pipeBuffer = 256 << 10
	// pipeStopTimeout is the time in seconds that the engine gives a pipe to
	// stop, above the 5 seconds that the pipe gives its connections.
	pipeStopTimeout = 10
	// pipeListening is what the pipe writes once its socket takes connections.
	pipeListening = "bootstrap: piping"
)

// limits are what the platform bounds on one engine.
type limits struct {
	processes int64 // of each container; 0 is none
	memory    int64 // of the workload; 0 is none
	swap      bool  // the engine can bound swap too
	pipe      int64 // memory of the pipe; 0 is none
}

// hardened is the base of every container of a workload.
func (p *Platform) hardened(l limits) hostConfig {
	h := hostConfig{
		CapDrop:       []string{"ALL"},
		SecurityOpt:   []string{"no-new-privileges", "seccomp=" + p.seccomp},
		RestartPolicy: restartPolicy{Name: "no"},
		IpcMode:       "private",
		CgroupnsMode:  "private",
	}
	if l.processes > 0 {
		h.PidsLimit = &l.processes
	}
	return h
}

// logConfig bounds the output that the engine keeps for a container.
func (p *Platform) logConfig() *logConfig {
	return &logConfig{Type: logDriver, Config: map[string]string{
		"max-size": strconv.FormatInt(p.logSize, 10), "max-file": "1",
	}}
}

// relaySysctls keep the relay from forwarding packets, and let it listen on
// low ports without a capability.
func relaySysctls() map[string]string {
	return map[string]string{
		"net.ipv4.ip_forward":                 "0",
		"net.ipv6.conf.all.forwarding":        "0",
		"net.ipv4.ip_unprivileged_port_start": "0",
	}
}

// holderSysctls let the relay of [WithSocketRelay], which shares the holder's
// namespace, listen on low ports without a capability.
func holderSysctls() map[string]string {
	return map[string]string{"net.ipv4.ip_unprivileged_port_start": "0"}
}

// pipeSysctls bound the TCP buffers in the pipe's own network namespace, which
// would otherwise grow to the maxima of the engine's host. Only the maxima
// differ from the defaults of Linux: minimum, initial and maximum size.
func pipeSysctls() map[string]string {
	most := strconv.Itoa(pipeBuffer)
	return map[string]string{
		"net.ipv4.tcp_rmem": "4096 131072 " + most,
		"net.ipv4.tcp_wmem": "4096 16384 " + most,
	}
}

// sandbox is the objects of one workload on the engine.
type sandbox struct {
	set  objectSet
	mode netMode
	// files asks for the files volume also when nothing is mounted from it.
	files bool

	subnet  netip.Prefix
	relayIP netip.Addr

	network, filesVolume, relayVolume string // names
	socketVolume                      string // with [WithSocketRelay]
	networkID, filesID                string // filesID: the container that fills the volumes
	relayID, holderID, workloadID     string
	pipeID                            string // with [WithSocketRelay]

	image  string // the ID of the workload's image
	user   string // what the workload runs as
	limits limits
	mounts []mount
	// volumes are the anonymous volumes that the image declares.
	volumes map[string]struct{}
}

// plan is what the workload's container has to be.
type plan struct {
	image    string
	volumes  map[string]struct{}
	target   isolation.Target
	argv     []string
	env      []string
	workDir  string
	user     string // as the launch says
	runsAs   string // the user of the launch, or of the image
	readOnly bool
	inject   []isolation.Injection
	ports    []uint16
	subnet   netip.Prefix
}

// relayFiles are the configuration of the relay of a sandbox.
func (p *Platform) relayFiles(s *sandbox, ports []uint16, dns bool) (map[string][]byte, error) {
	config := bootstrap.RelayConfig{
		Listen: s.relayIP, Ports: ports, DNS: dns,
		Gateway: p.gateway.Address.String(), ServerName: p.gateway.ServerName,
	}
	if s.mode == viaSocket {
		config.GatewaySocket = socketPath
	}
	c, err := config.Marshal()
	if err != nil {
		return nil, fmt.Errorf("docker: relay configuration: %w", err)
	}
	return map[string][]byte{bootstrap.RelayConfigFile: c, bootstrap.RootsFile: p.gateway.RootsPEM}, nil
}

// putFiles writes small files into a directory of a container, also one that
// never starts.
func (p *Platform) putFiles(ctx context.Context, container, dir string, files map[string][]byte) error {
	return p.api.upload(ctx, http.MethodPut, "/containers/"+container+"/archive", url.Values{"path": {dir}},
		func(w *tar.Writer) error {
			for name, content := range files {
				if err := tarFile(w, name, 0o444, content); err != nil {
					return err
				}
			}
			return nil
		})
}

// build creates the objects of a workload of the sandbox's mode; with a relay
// on a network of its own the network, the volumes, the relay, the holder and
// the workload's container, which gets no process. The caller removes what was created when it fails.
func (p *Platform) build(ctx context.Context, pf *preflight, s *sandbox, w plan, token []byte) error {
	set, helper := s.set, pf.helper
	s.limits, s.user = pf.limits, w.runsAs
	s.image, s.volumes = w.image, w.volumes
	switch s.mode {
	case noNetwork:
		return p.buildNoNetwork(ctx, helper, s, w)
	case viaSocket:
		err := p.buildSocketRelay(ctx, helper, s, w, token)
		// Only the pipe has these settings.
		if says(err, "tcp_rmem") || says(err, "tcp_wmem") {
			return errors.Join(refusedEngine(pf.engine.String(), "the engine refuses the TCP buffer settings of the pipe",
				"use an engine that sets net.ipv4.tcp_rmem and net.ipv4.tcp_wmem in a container's own network namespace, "+
					"or leave WithSocketRelay out"), err)
		}
		return err
	case viaRelay: // below
	}
	s.network = set.name("net")
	id, subnet, err := p.createNetwork(ctx, networkCreate{
		Name: s.network, Driver: "bridge", Internal: true, Options: isolatedOptions(), Labels: set.labels,
	}, w.subnet)
	if err != nil {
		return err
	}
	s.networkID, s.subnet, s.relayIP = id, subnet, host(subnet, 2)

	if s.filesVolume, err = p.createVolume(ctx, set, "files"); err != nil {
		return err
	}
	if s.relayVolume, err = p.createVolume(ctx, set, "relay"); err != nil {
		return err
	}
	if err := p.createFiller(ctx, helper, s, map[string]string{"/files": s.filesVolume, "/relay": s.relayVolume}); err != nil {
		return err
	}
	if err := p.fill(ctx, s, w); err != nil {
		return err
	}

	// DNS is on until the gateway has answered through the relay.
	if err := p.configureRelay(ctx, s, w.ports, token); err != nil {
		return err
	}
	if err := p.startRelay(ctx, helper, s); err != nil {
		return err
	}

	// Names are asked of the relay only.
	err = p.startHolder(ctx, helper, s, s.network, s.relayIP.String(),
		&networkingConfig{EndpointsConfig: map[string]endpointConfig{
			s.network: {IPAMConfig: &endpointIPAM{IPv4Address: host(subnet, 3).String()}},
		}})
	if err != nil {
		return err
	}
	return p.createWorkload(ctx, s, w)
}

// buildNoNetwork creates the holder in network mode none, the files volume if
// something is mounted from it, and the workload's container.
func (p *Platform) buildNoNetwork(ctx context.Context, helper string, s *sandbox, w plan) error {
	if s.files || slices.ContainsFunc(w.inject, func(in isolation.Injection) bool { return !in.Copy }) {
		var err error
		if s.filesVolume, err = p.createVolume(ctx, s.set, "files"); err != nil {
			return err
		}
		if err := p.createFiller(ctx, helper, s, map[string]string{"/files": s.filesVolume}); err != nil {
			return err
		}
		if err := p.fill(ctx, s, w); err != nil {
			return err
		}
	}
	if err := p.startHolder(ctx, helper, s, "none", loopbackDNS, nil); err != nil {
		return err
	}
	return p.createWorkload(ctx, s, w)
}

// buildSocketRelay creates the objects of a workload of [WithSocketRelay]: the
// volumes, the pipe, the holder in network mode none, the relay in the holder's
// namespace and the workload's container there too.
func (p *Platform) buildSocketRelay(ctx context.Context, helper string, s *sandbox, w plan, token []byte) error {
	set := s.set
	s.relayIP = loopback()
	var err error
	if s.filesVolume, err = p.createVolume(ctx, set, "files"); err != nil {
		return err
	}
	if s.relayVolume, err = p.createVolume(ctx, set, "relay"); err != nil {
		return err
	}
	if s.socketVolume, err = p.createVolume(ctx, set, "sock"); err != nil {
		return err
	}
	volumes := map[string]string{"/files": s.filesVolume, "/relay": s.relayVolume, "/sock": s.socketVolume}
	if err := p.createFiller(ctx, helper, s, volumes); err != nil {
		return err
	}
	if err := p.fill(ctx, s, w); err != nil {
		return err
	}
	if err := p.configurePipe(ctx, s); err != nil {
		return err
	}
	if err := p.configureRelay(ctx, s, w.ports, token); err != nil {
		return err
	}
	// The relay does not wait for the socket: the pipe has to listen first.
	if err := p.startPipe(ctx, helper, s); err != nil {
		return err
	}
	if err := p.startHolder(ctx, helper, s, "none", loopbackDNS, nil); err != nil {
		return err
	}
	if err := p.startRelay(ctx, helper, s); err != nil {
		return err
	}
	return p.createWorkload(ctx, s, w)
}

// configureRelay writes the configuration and the token of the relay into its
// volume. DNS is on until the gateway has answered through the relay.
func (p *Platform) configureRelay(ctx context.Context, s *sandbox, ports []uint16, token []byte) error {
	files, err := p.relayFiles(s, ports, true)
	if err != nil {
		return err
	}
	files[bootstrap.TokenFile] = token
	return p.putFiles(ctx, s.filesID, "/relay", files)
}

// configurePipe gives the directory of the socket, the root of its volume, to
// the user of the pipe and the relay, closed to everybody else, and writes the
// configuration of the pipe into it. The pipe refuses any other directory. The
// engine keeps the owner of an entry of the archive.
func (p *Platform) configurePipe(ctx context.Context, s *sandbox) error {
	config, err := bootstrap.PipeConfig{
		Socket: socketPath, Address: p.gateway.Address.String(), MaxConnections: pipeConnections,
	}.Marshal()
	if err != nil {
		return fmt.Errorf("docker: pipe configuration: %w", err)
	}
	return p.api.upload(ctx, http.MethodPut, "/containers/"+s.filesID+"/archive", url.Values{"path": {"/"}},
		func(w *tar.Writer) error {
			err := w.WriteHeader(&tar.Header{
				Typeflag: tar.TypeDir, Name: "sock/", Mode: 0o700, Uid: helperID, Gid: helperID,
			})
			if err != nil {
				return fmt.Errorf("docker: write archive: %w", err)
			}
			return tarFile(w, "sock/"+bootstrap.PipeConfigFile, 0o444, config)
		})
}

// startPipe creates and starts the pipe, an ordinary container on the uplink,
// and waits until it listens.
func (p *Platform) startPipe(ctx context.Context, helper string, s *sandbox) error {
	pipe := p.hardened(s.limits)
	pipe.NetworkMode = p.uplink
	pipe.ReadonlyRootfs = true
	pipe.Sysctls = pipeSysctls()
	if s.limits.pipe > 0 {
		pipe.Memory = s.limits.pipe
		if s.limits.swap {
			pipe.MemorySwap = s.limits.pipe
		}
	}
	pipe.Mounts = []mount{{
		Type: "volume", Source: s.socketVolume, Target: socketDir,
		VolumeOptions: &volumeOptions{NoCopy: true},
	}}
	stop := pipeStopTimeout
	id, err := p.createContainer(ctx, s.set, "pipe", containerCreate{
		Image: helper, Entrypoint: []string{binaryPath, "pipe", "--config", socketDir}, User: helperUser,
		StopTimeout: &stop, HostConfig: pipe,
	})
	if err != nil {
		return err
	}
	s.pipeID = id
	if err := p.startContainer(ctx, id); err != nil {
		return err
	}
	return p.awaitPipe(ctx, s)
}

// awaitPipe waits until the pipe says that it listens, at most the ready
// timeout.
func (p *Platform) awaitPipe(ctx context.Context, s *sandbox) error {
	deadline := p.clock.Now().Add(p.readyTimeout)
	for {
		call, cancel := context.WithTimeout(ctx, p.callTimeout)
		var out bytes.Buffer
		err := p.logs(call, s.pipeID, &out, &out, maxProbe)
		cancel()
		if err != nil {
			return err
		}
		if strings.Contains(out.String(), pipeListening) {
			return nil
		}
		if err := p.pipeAlive(ctx, s); err != nil {
			return err
		}
		if !p.clock.Now().Before(deadline) {
			return fmt.Errorf("%w: it does not listen after %s", errPipe, p.readyTimeout)
		}
		if err := p.pause(ctx); err != nil {
			return err
		}
	}
}

// createFiller creates a container that never starts, through which the
// volumes, given by where it mounts them, are filled.
func (p *Platform) createFiller(ctx context.Context, helper string, s *sandbox, volumes map[string]string) error {
	fill := p.hardened(s.limits)
	fill.NetworkMode = "none"
	for _, at := range slices.Sorted(maps.Keys(volumes)) {
		fill.Mounts = append(fill.Mounts, mount{
			Type: "volume", Source: volumes[at], Target: at, VolumeOptions: &volumeOptions{NoCopy: true},
		})
	}
	var err error
	s.filesID, err = p.createContainer(ctx, s.set, "fill", containerCreate{
		Image: helper, Entrypoint: []string{binaryPath, "version"}, User: helperUser,
		HostConfig: fill,
	})
	return err
}

// startHolder creates and starts the container whose network namespace the
// workload shares. No search domain is added to its resolver.
func (p *Platform) startHolder(ctx context.Context, helper string, s *sandbox, network, dns string,
	endpoints *networkingConfig,
) error {
	holder := p.hardened(s.limits)
	holder.NetworkMode = network
	holder.ReadonlyRootfs = true
	holder.DNS = []string{dns}
	holder.DNSSearch = []string{"."}
	if s.mode == viaSocket {
		holder.Sysctls = holderSysctls()
	}
	var err error
	s.holderID, err = p.createContainer(ctx, s.set, "holder", containerCreate{
		Image: helper, Entrypoint: []string{binaryPath, "hold"}, User: helperUser, HostConfig: holder,
		NetworkingConfig: endpoints,
	})
	if err != nil {
		return err
	}
	return p.startContainer(ctx, s.holderID)
}

// startRelay creates and starts the relay: on the workload's network and on the
// uplink, or, with [WithSocketRelay], in the holder's namespace.
func (p *Platform) startRelay(ctx context.Context, helper string, s *sandbox) error {
	relay := p.hardened(s.limits)
	relay.ReadonlyRootfs = true
	relay.Mounts = []mount{{
		Type: "volume", Source: s.relayVolume, Target: bootstrap.DefaultConfigDir, ReadOnly: true,
		VolumeOptions: &volumeOptions{NoCopy: true},
	}}
	var endpoints *networkingConfig
	if s.mode == viaSocket {
		relay.NetworkMode = "container:" + s.holderID
		relay.Mounts = append(relay.Mounts, mount{
			Type: "volume", Source: s.socketVolume, Target: socketDir, ReadOnly: true,
			VolumeOptions: &volumeOptions{NoCopy: true},
		})
	} else {
		relay.NetworkMode = s.network
		relay.Sysctls = relaySysctls()
		endpoints = &networkingConfig{EndpointsConfig: map[string]endpointConfig{
			s.network: {IPAMConfig: &endpointIPAM{IPv4Address: s.relayIP.String()}},
		}}
	}
	id, err := p.createContainer(ctx, s.set, "relay", containerCreate{
		Image: helper, Entrypoint: []string{binaryPath, "relay"}, User: helperUser, HostConfig: relay,
		NetworkingConfig: endpoints,
	})
	if err != nil {
		return err
	}
	s.relayID = id
	if s.mode == viaRelay {
		err = p.api.mutate(ctx, http.MethodPost, "/networks/"+url.PathEscape(p.uplink)+"/connect", nil,
			map[string]any{"Container": id}, nil)
		if err != nil {
			return err
		}
	}
	return p.startContainer(ctx, id)
}

// fill writes the mounted injections into the files volume.
func (p *Platform) fill(ctx context.Context, s *sandbox, w plan) error {
	n := 0
	for _, in := range w.inject {
		if in.Copy {
			continue
		}
		name := "f" + strconv.Itoa(n)
		n++
		if err := p.inject(ctx, s.filesID, "/files", name, in, w.target); err != nil {
			return err
		}
		s.mounts = append(s.mounts, mount{
			Type: "volume", Source: s.filesVolume, Target: in.Path, ReadOnly: true,
			VolumeOptions: &volumeOptions{NoCopy: true, Subpath: name},
		})
	}
	return nil
}

// inject writes one injection, opened for the platform of the image.
func (p *Platform) inject(ctx context.Context, container, dir, name string, in isolation.Injection, t isolation.Target) error {
	// Open gets ctx itself: the body that it returns may end with it.
	wait, cancel := context.WithTimeout(ctx, p.callTimeout)
	defer cancel()
	blob, err := bounded(wait, func() (isolation.Blob, error) { return in.Open(ctx, t) }, func(late isolation.Blob) {
		if late.Body != nil {
			_ = late.Body.Close()
		}
	})
	if err != nil {
		return fmt.Errorf("docker: injection %q: %w", clean(in.Path), err)
	}
	var opened atomic.Bool
	err = p.api.upload(ctx, http.MethodPut, "/containers/"+container+"/archive", url.Values{"path": {dir}},
		func(w *tar.Writer) error {
			opened.Store(true)
			return tarBlob(w, name, int64(in.Mode&fs.ModePerm), blob)
		})
	if !opened.Load() && blob.Body != nil {
		_ = blob.Body.Close()
	}
	if err != nil {
		return fmt.Errorf("docker: injection %q: %w", clean(in.Path), err)
	}
	return nil
}

func (p *Platform) createWorkload(ctx context.Context, s *sandbox, w plan) error {
	hc := p.hardened(s.limits)
	if s.limits.memory > 0 {
		hc.Memory = s.limits.memory
		if s.limits.swap {
			hc.MemorySwap = s.limits.memory
		}
	}
	hc.NetworkMode = "container:" + s.holderID
	hc.ReadonlyRootfs = w.readOnly
	hc.Mounts = s.mounts
	id, err := p.createContainer(ctx, s.set, "workload", containerCreate{
		Image: w.image, Entrypoint: w.argv[:1], Cmd: w.argv[1:], Env: w.env,
		WorkingDir: w.workDir, User: w.user, HostConfig: hc,
	})
	if err != nil {
		return err
	}
	s.workloadID = id
	for _, in := range w.inject {
		if !in.Copy {
			continue
		}
		name := strings.TrimPrefix(in.Path, "/")
		if err := p.inject(ctx, id, "/", name, in, w.target); err != nil {
			return err
		}
	}
	return nil
}
