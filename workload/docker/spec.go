package docker

import (
	"archive/tar"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// helperUser runs the relay and the holder.
const helperUser = "65532:65532"

// hardened is the base of every container of a workload.
func hardened() hostConfig {
	return hostConfig{
		CapDrop:       []string{"ALL"},
		SecurityOpt:   []string{"no-new-privileges"},
		RestartPolicy: restartPolicy{Name: "no"},
		IpcMode:       "private",
		CgroupnsMode:  "private",
	}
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

// sandbox is the objects of one workload on the engine.
type sandbox struct {
	set     objectSet
	subnet  netip.Prefix
	relayIP netip.Addr

	network, filesVolume, relayVolume string // names
	networkID, filesID                string // filesID: the container that fills the volumes
	relayID, holderID, workloadID     string

	image  string // the ID of the workload's image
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
	user     string
	readOnly bool
	inject   []isolation.Injection
	ports    []uint16
	subnet   netip.Prefix
}

// relayFiles are the configuration of a relay.
func (p *Platform) relayFiles(listen netip.Addr, ports []uint16, dns bool) (map[string][]byte, error) {
	c, err := bootstrap.RelayConfig{
		Listen: listen, Ports: ports, DNS: dns,
		Gateway: p.gateway.Address.String(), ServerName: p.gateway.ServerName,
	}.Marshal()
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

// build creates the network, the volumes, the relay, the holder and the
// workload's container, which gets no process. The caller removes what was
// created when it fails.
func (p *Platform) build(ctx context.Context, helper string, s *sandbox, w plan, token []byte) error {
	set := s.set
	s.network = set.name("net")
	id, subnet, err := p.createNetwork(ctx, networkCreate{
		Name: s.network, Driver: "bridge", Internal: true, Options: isolatedOptions(), Labels: set.labels,
	}, w.subnet)
	if err != nil {
		return err
	}
	s.networkID, s.subnet, s.relayIP = id, subnet, host(subnet, 2)
	s.image, s.volumes = w.image, w.volumes

	if s.filesVolume, err = p.createVolume(ctx, set, "files"); err != nil {
		return err
	}
	if s.relayVolume, err = p.createVolume(ctx, set, "relay"); err != nil {
		return err
	}
	// A container that never starts, through which the volumes are filled.
	s.filesID, err = p.createContainer(ctx, set, "fill", containerCreate{
		Image: helper, Entrypoint: []string{binaryPath, "version"}, User: helperUser,
		HostConfig: hostConfig{
			NetworkMode: "none", CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"},
			Mounts: []mount{
				{Type: "volume", Source: s.filesVolume, Target: "/files", VolumeOptions: &volumeOptions{NoCopy: true}},
				{Type: "volume", Source: s.relayVolume, Target: "/relay", VolumeOptions: &volumeOptions{NoCopy: true}},
			},
		},
	})
	if err != nil {
		return err
	}
	if err := p.fill(ctx, s, w); err != nil {
		return err
	}

	// DNS is on until the gateway has answered through the relay.
	files, err := p.relayFiles(s.relayIP, w.ports, true)
	if err != nil {
		return err
	}
	files[bootstrap.TokenFile] = token
	if err := p.putFiles(ctx, s.filesID, "/relay", files); err != nil {
		return err
	}
	if err := p.startRelay(ctx, helper, s); err != nil {
		return err
	}

	holder := hardened()
	holder.NetworkMode = s.network
	holder.ReadonlyRootfs = true
	// Names are asked of the relay only, and no search domain is added.
	holder.DNS = []string{s.relayIP.String()}
	holder.DNSSearch = []string{"."}
	s.holderID, err = p.createContainer(ctx, set, "holder", containerCreate{
		Image: helper, Entrypoint: []string{binaryPath, "hold"}, User: helperUser, HostConfig: holder,
		NetworkingConfig: &networkingConfig{EndpointsConfig: map[string]endpointConfig{
			s.network: {IPAMConfig: &endpointIPAM{IPv4Address: host(subnet, 3).String()}},
		}},
	})
	if err != nil {
		return err
	}
	if err := p.startContainer(ctx, s.holderID); err != nil {
		return err
	}
	return p.createWorkload(ctx, s, w)
}

// startRelay creates and starts the relay, on the workload's network and on
// the uplink.
func (p *Platform) startRelay(ctx context.Context, helper string, s *sandbox) error {
	relay := hardened()
	relay.NetworkMode = s.network
	relay.ReadonlyRootfs = true
	relay.Sysctls = relaySysctls()
	relay.Mounts = []mount{{
		Type: "volume", Source: s.relayVolume, Target: bootstrap.DefaultConfigDir, ReadOnly: true,
		VolumeOptions: &volumeOptions{NoCopy: true},
	}}
	id, err := p.createContainer(ctx, s.set, "relay", containerCreate{
		Image: helper, Entrypoint: []string{binaryPath, "relay"}, User: helperUser, HostConfig: relay,
		NetworkingConfig: &networkingConfig{EndpointsConfig: map[string]endpointConfig{
			s.network: {IPAMConfig: &endpointIPAM{IPv4Address: s.relayIP.String()}},
		}},
	})
	if err != nil {
		return err
	}
	s.relayID = id
	err = p.api.mutate(ctx, http.MethodPost, "/networks/"+url.PathEscape(p.uplink)+"/connect", nil,
		map[string]any{"Container": id}, nil)
	if err != nil {
		return err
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
	blob, err := in.Open(ctx, t)
	if err != nil {
		return fmt.Errorf("docker: injection %q: %w", clean(in.Path), err)
	}
	opened := false
	err = p.api.upload(ctx, http.MethodPut, "/containers/"+container+"/archive", url.Values{"path": {dir}},
		func(w *tar.Writer) error {
			opened = true
			return tarBlob(w, name, int64(in.Mode&fs.ModePerm), blob)
		})
	if !opened && blob.Body != nil {
		_ = blob.Body.Close()
	}
	if err != nil {
		return fmt.Errorf("docker: injection %q: %w", clean(in.Path), err)
	}
	return nil
}

func (p *Platform) createWorkload(ctx context.Context, s *sandbox, w plan) error {
	hc := hardened()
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
