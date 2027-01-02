package docker

import (
	"errors"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// socketLaunch is a launch with a gateway and the zero Profile.
func socketLaunch(id string) isolation.Launch {
	l := testLaunch(id)
	l.Profile = isolation.Profile{}
	return l
}

func socketPlatform(t *testing.T, f *fakeEngine, opts ...Option) *Platform {
	t.Helper()
	return f.platform(t, append([]Option{WithSocketRelay()}, opts...)...)
}

// The released contract of platforms holds with the option too.
func TestSocketRelayConformance(t *testing.T) {
	t.Parallel()
	requireAll(t, isolationtest.Check(t, func(t *testing.T) isolationtest.Fixture {
		t.Helper()
		return fakeFixtureWith(t, true)
	}))
}

// A workload with a pipe needs no waiver, reaches the gateway and gets no
// network of its own.
func TestSocketRelay(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := socketPlatform(t, f)
	report, err := p.Validate(t.Context(), isolation.Profile{})
	if err != nil {
		t.Fatal(err)
	}
	if report.NoNetwork {
		t.Error("Validate says NoNetwork")
	}
	wantNothingLeft(t, f)

	from := 0
	f.locked(func() { from = len(f.requests) })
	in := prepare(t, p, socketLaunch("a"))
	r := in.Report()
	if r.NoNetwork || len(r.Waivers) != 0 {
		t.Errorf("report = %+v", r)
	}
	gateway := 0
	for _, finding := range r.Findings {
		if strings.HasPrefix(string(finding.Guarantee), "gateway.") {
			gateway++
		}
		if finding.Level != isolation.Enforced {
			t.Errorf("%s is %s: %s", finding.Guarantee, finding.Level, finding.Detail)
		}
		if strings.Contains(finding.Detail, "rp_filter") {
			t.Errorf("%s: %s", finding.Guarantee, finding.Detail)
		}
		if finding.Guarantee == isolation.NoHost && !slices.Contains(finding.Probes, "bound_udp") {
			t.Errorf("no_host without a bound socket: %+v", finding)
		}
	}
	if gateway != 3 {
		t.Errorf("%d findings of the gateway", gateway)
	}

	f.locked(func() {
		// The pipe listens before the relay starts, and the holder is there
		// before the relay that shares its namespace.
		var created []string
		for _, call := range f.requests[from:] {
			if role, ok := strings.CutPrefix(call, "POST /containers/create?"); ok &&
				slices.Contains([]string{"fill", "pipe", "holder", "relay", "workload"}, role) {
				created = append(created, role)
			}
		}
		if want := []string{"fill", "pipe", "holder", "relay", "workload"}; !slices.Equal(created, want) {
			t.Errorf("containers were made in the order %v, want %v", created, want)
		}
		if len(f.networks) != 2 || len(f.volumes) != 3 {
			t.Errorf("%d networks, %d volumes", len(f.networks), len(f.volumes))
		}
		holder, relay, pipe, work := f.role("holder", "a", 1), f.role("relay", "a", 1),
			f.role("pipe", "a", 1), f.role("workload", "a", 1)
		h := holder.spec.HostConfig
		if h.NetworkMode != "none" || !slices.Equal(h.DNS, []string{"127.0.0.1"}) ||
			!maps.Equal(h.Sysctls, map[string]string{"net.ipv4.ip_unprivileged_port_start": "0"}) {
			t.Errorf("holder: %s", fmtConfig(h))
		}
		for name, c := range map[string]*fakeContainer{"relay": relay, "workload": work} {
			if h := c.spec.HostConfig; h.NetworkMode != "container:"+holder.id || len(h.Sysctls) != 0 ||
				len(h.DNS) != 0 || len(c.networks) != 0 {
				t.Errorf("%s: %s", name, fmtConfig(h))
			}
		}
		config, token := f.relayConfig(relay)
		if config.Listen != netip.MustParseAddr("127.0.0.1") || config.GatewaySocket != "/run/pipe/gateway.sock" ||
			!config.DNS || token != goodToken {
			t.Errorf("relay: %+v", config)
		}
		socket := relay.spec.HostConfig.Mounts[1]
		if socket.Target != "/run/pipe" || !socket.ReadOnly || !socket.VolumeOptions.NoCopy {
			t.Errorf("the relay mounts %+v", socket)
		}
		pipeHost := pipe.spec.HostConfig
		if pipeHost.NetworkMode != "bridge" || !pipeHost.ReadonlyRootfs || pipeHost.Memory != 512<<20 ||
			pipeHost.MemorySwap != 512<<20 || pipe.spec.StopTimeout == nil || *pipe.spec.StopTimeout <= 5 ||
			pipe.spec.User != helperUser || len(pipe.spec.Env) != 0 {
			t.Errorf("pipe: %+v %s", pipe.spec, fmtConfig(pipeHost))
		}
		if m := pipeHost.Mounts; len(m) != 1 || m[0].Source != socket.Source || m[0].Target != "/run/pipe" || m[0].ReadOnly ||
			!m[0].VolumeOptions.NoCopy {
			t.Errorf("the pipe mounts %+v", m)
		}
		// Exactly these kernel settings, and the limit on connections.
		want := map[string]string{
			"net.ipv4.tcp_rmem": "4096 131072 262144",
			"net.ipv4.tcp_wmem": "4096 16384 262144",
		}
		if !maps.Equal(pipeHost.Sysctls, want) {
			t.Errorf("settings of the pipe: %v", pipeHost.Sysctls)
		}
		content, _ := f.file(pipe, socketDir+"/"+bootstrap.PipeConfigFile)
		if pc, err := bootstrap.ParsePipeConfig(content); err != nil || pc.MaxConnections != 512 {
			t.Errorf("pipe configuration: %+v, %v", pc, err)
		}
		// The pipe has no token and none of the workload's files.
		for name, content := range f.volumes[socket.Source].files {
			if name != bootstrap.PipeConfigFile || strings.Contains(string(content), goodToken) {
				t.Errorf("the socket volume holds %s: %s", name, content)
			}
		}
		for _, m := range work.spec.HostConfig.Mounts {
			if m.Source == socket.Source || m.Target == "/run/pipe" {
				t.Errorf("the workload mounts %+v", m)
			}
		}
	})
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantNothingLeft(t, f)
}

// Without DNS the relay is started again without it, and keeps its socket.
func TestSocketRelayWithoutDNS(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	l := socketLaunch("a")
	l.DNS = false
	prepare(t, socketPlatform(t, f), l)
	f.locked(func() {
		config, _ := f.relayConfig(f.role("relay", "a", 1))
		if config.DNS || config.GatewaySocket != socketPath {
			t.Errorf("relay: %+v", config)
		}
	})
}

// The option changes nothing of a workload without a network.
func TestSocketRelayNoNetwork(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	in := prepareOffline(t, socketPlatform(t, f), offlineLaunch("a"))
	if !in.Report().NoNetwork {
		t.Error("the report does not say NoNetwork")
	}
	f.locked(func() {
		if len(f.containers) != 2 || len(f.volumes) != 0 {
			t.Errorf("%d containers, %d volumes", len(f.containers), len(f.volumes))
		}
		if h := f.role("holder", "a", 1).spec.HostConfig; len(h.Sysctls) != 0 {
			t.Errorf("holder: %s", fmtConfig(h))
		}
	})
}

// There is no network, so a subnet cannot be given.
func TestSocketRelaySubnet(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	l := socketLaunch("a")
	l.Subnet = netip.MustParsePrefix("10.1.2.0/29")
	_, err := socketPlatform(t, f).Prepare(t.Context(), l)
	if err == nil || !strings.Contains(err.Error(), "no subnet") {
		t.Errorf("Prepare = %v", err)
	}
	wantNothingLeft(t, f)
}

// A pipe that ends or never listens fails the launch, which leaves nothing.
func TestSocketRelayPipeFails(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		change func(*fakeEngine)
		want   string
	}{
		"ends":          {func(f *fakeEngine) { f.pipeExit = true }, "ended with exit code 1: bootstrap: forced to end"},
		"never listens": {func(f *fakeEngine) { f.pipeSilent = true }, "does not listen"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			p := socketPlatform(t, f)
			if _, err := p.Validate(t.Context(), isolation.Profile{}); err != nil {
				t.Fatal(err)
			}
			f.locked(func() { tt.change(f) })
			_, err := p.Validate(t.Context(), isolation.Profile{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Validate = %v", err)
			}
			wantNothingLeft(t, f)
		})
	}
}

// An engine that refuses the settings of the pipe is refused, at whichever
// request it says so, and nothing is left. Another error stays what it is.
func TestSocketRelayPipeSettingsRefused(t *testing.T) {
	t.Parallel()
	const runc = "OCI runtime create failed: open sysctl net.ipv4.tcp_rmem file: permission denied"
	for name, tt := range map[string]struct {
		at, message string
		refused     bool
	}{
		"create": {"create", "sysctl net.ipv4.tcp_wmem is not allowed", true},
		"start":  {"start", runc, true},
		"other":  {"start", "no space left on device", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			p := socketPlatform(t, f)
			f.locked(func() { f.pipeRefused, f.pipeRefusal = tt.at, tt.message })
			_, err := p.Validate(t.Context(), isolation.Profile{})
			var refusal *isolation.RefusedError
			if errors.As(err, &refusal) != tt.refused {
				t.Fatalf("error = %v", err)
			}
			if tt.refused && !strings.Contains(err.Error(), "refuses the TCP buffer settings") {
				t.Errorf("error = %v", err)
			}
			var engine *EngineError
			if !errors.As(err, &engine) || engine.Message != tt.message {
				t.Errorf("the engine's answer is lost: %v", err)
			}
			_, err = p.Prepare(t.Context(), socketLaunch("a"))
			if errors.As(err, &refusal) != tt.refused {
				t.Errorf("Prepare = %v", err)
			}
			wantNothingLeft(t, f)
		})
	}
}

// An engine that cannot limit memory gets a pipe without a limit.
func TestSocketRelayNoMemoryLimit(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.locked(func() { f.info.MemoryLimit, f.info.SwapLimit = false, false })
	var logs syncBuffer
	prepare(t, socketPlatform(t, f, WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))), socketLaunch("a"))
	f.locked(func() {
		if h := f.role("pipe", "a", 1).spec.HostConfig; h.Memory != 0 {
			t.Errorf("pipe: %s", fmtConfig(h))
		}
	})
	if !strings.Contains(logs.String(), "cannot limit the memory of a pipe") {
		t.Error("no warning:", logs.String())
	}
}

// What is read back of a workload with a pipe refuses whatever is waived.
func TestSocketRelayRefusals(t *testing.T) {
	t.Parallel()
	container := func(role string, change func(*containerInspect)) func(string, any) {
		return func(r string, o any) {
			if c, ok := o.(*containerInspect); ok && r == role {
				change(c)
			}
		}
	}
	extraNetwork := func(c *containerInspect) {
		c.NetworkSettings.Networks["other"] = c.NetworkSettings.Networks["none"]
	}
	setting := func(c *containerInspect) {
		if c.HostConfig.Sysctls == nil {
			c.HostConfig.Sysctls = map[string]string{}
		}
		c.HostConfig.Sysctls["net.ipv4.ip_forward"] = "1"
	}
	tests := map[string]struct {
		tamper func(string, any)
		want   isolation.Guarantee
	}{
		"holder with a second network": {container("holder", extraNetwork), isolation.FixedNetwork},
		"holder with another setting":  {container("holder", setting), isolation.NoRouting},
		"holder without the setting": {container("holder", func(c *containerInspect) {
			c.HostConfig.Sysctls = nil
		}), isolation.NoRouting},
		"holder with another DNS": {container("holder", func(c *containerInspect) {
			c.HostConfig.DNS = []string{"192.0.2.1"}
		}), isolation.NoForeignDNS},
		"workload with a network": {container("workload", func(c *containerInspect) {
			c.NetworkSettings.Networks["other"] = c.NetworkSettings.Networks[""]
		}), isolation.FixedNetwork},
		"workload with a setting": {container("workload", setting), isolation.NoRouting},
		"relay with a setting":    {container("relay", setting), isolation.NoRouting},
		"relay with a memory limit": {container("relay", func(c *containerInspect) {
			c.HostConfig.Memory = 1 << 20
		}), isolation.FailsClosed},
		"relay with a network": {container("relay", func(c *containerInspect) {
			c.NetworkSettings.Networks["other"] = c.NetworkSettings.Networks[""]
		}), isolation.ArrivalIdentity},
		"relay with a writable configuration": {container("relay", func(c *containerInspect) {
			c.Mounts[0].RW = true
		}), isolation.ArrivalIdentity},
		"pipe with a setting": {container("pipe", setting), isolation.NoRouting},
		"pipe without its settings": {container("pipe", func(c *containerInspect) {
			c.HostConfig.Sysctls = nil
		}), isolation.NoRouting},
		"pipe with larger receive buffers": {container("pipe", func(c *containerInspect) {
			c.HostConfig.Sysctls["net.ipv4.tcp_rmem"] = "4096 131072 6291456"
		}), isolation.NoRouting},
		"pipe with larger send buffers": {container("pipe", func(c *containerInspect) {
			c.HostConfig.Sysctls["net.ipv4.tcp_wmem"] = "4096 16384 4194304"
		}), isolation.NoRouting},
		"relay elsewhere": {container("relay", func(c *containerInspect) {
			c.HostConfig.NetworkMode = "bridge"
		}), isolation.ArrivalIdentity},
		"relay with a writable socket": {container("relay", func(c *containerInspect) {
			c.Mounts[1].RW = true
		}), isolation.ArrivalIdentity},
		"relay with another mount": {container("relay", func(c *containerInspect) {
			c.Mounts = append(c.Mounts, mountPoint{Type: "volume", Name: "v", Destination: "/v"})
		}), isolation.ArrivalIdentity},
		"pipe on a second network": {container("pipe", func(c *containerInspect) {
			c.NetworkSettings.Networks["other"] = c.NetworkSettings.Networks["bridge"]
		}), isolation.ArrivalIdentity},
		"pipe with another mount": {container("pipe", func(c *containerInspect) {
			c.Mounts = append(c.Mounts, mountPoint{Type: "volume", Name: "v", Destination: "/v"})
		}), isolation.ArrivalIdentity},
		"pipe without a limit": {container("pipe", func(c *containerInspect) {
			c.HostConfig.Memory = 0
		}), isolation.FailsClosed},
		"pipe with another stop timeout": {container("pipe", func(c *containerInspect) {
			c.Config.StopTimeout = nil
		}), isolation.FailsClosed},
		"pipe privileged": {container("pipe", func(c *containerInspect) { c.HostConfig.Privileged = true }), isolation.NoRawSockets},
		"pipe as another user": {container("pipe", func(c *containerInspect) {
			c.Config.User = "0:0"
		}), isolation.NoHost},
	}
	waived := map[isolation.Guarantee]string{}
	for _, g := range isolation.Guarantees() {
		waived[g] = "the test waives it"
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			p := socketPlatform(t, f)
			if _, err := p.Validate(t.Context(), isolation.Profile{}); err != nil {
				t.Fatal(err)
			}
			f.locked(func() { f.tamper = tt.tamper })
			for _, profile := range []isolation.Profile{{}, {Waive: waived}} {
				l := socketLaunch("a")
				l.Profile = profile
				_, err := p.Prepare(t.Context(), l)
				wantRefused(t, err, tt.want)
				wantNothingLeft(t, f)
			}
		})
	}
}

// What is reached refuses.
func TestSocketRelayReached(t *testing.T) {
	t.Parallel()
	for target, want := range map[string]isolation.Guarantee{
		"interface-any": isolation.NoDirectTCP4, "bound-host": isolation.NoHost, "neighbor-tcp": isolation.NoNeighbours,
	} {
		f := newFake(t)
		p := socketPlatform(t, f)
		if _, err := p.Validate(t.Context(), isolation.Profile{}); err != nil {
			t.Fatal(err)
		}
		f.locked(func() { f.reachable[target] = true })
		_, err := p.Prepare(t.Context(), socketLaunch("a"))
		wantRefused(t, err, want)
		wantNothingLeft(t, f)
	}
}

// The loss of the pipe or of the relay, and a change of a network, break the
// workload, before and after the start, with and without an event.
func TestSocketRelayBreaks(t *testing.T) {
	t.Parallel()
	of := func(f *fakeEngine, role string) *fakeContainer { return f.role(role, "a", 1) }
	changes := map[string]func(*fakeEngine){
		"the pipe ended":                  func(f *fakeEngine) { f.end(of(f, "pipe"), 137) },
		"the relay ended":                 func(f *fakeEngine) { f.end(of(f, "relay"), 137) },
		"the holder ended":                func(f *fakeEngine) { f.end(of(f, "holder"), 137) },
		"the pipe ended without an event": func(f *fakeEngine) { of(f, "pipe").status = "exited" },
		"the pipe on a second network": func(f *fakeEngine) {
			f.emit("network", "connect", "other-id", map[string]string{"container": of(f, "pipe").id})
		},
		"the pipe off the uplink": func(f *fakeEngine) {
			pipe := of(f, "pipe")
			delete(pipe.networks, "bridge")
			f.emit("network", "disconnect", "bridge-id", map[string]string{"container": pipe.id})
		},
		"a network of the relay": func(f *fakeEngine) {
			f.emit("network", "connect", "other-id", map[string]string{"container": of(f, "relay").id})
		},
		"a network of the workload": func(f *fakeEngine) {
			f.emit("network", "connect", "other-id", map[string]string{"container": of(f, "workload").id})
		},
		"a network attached to the holder": func(f *fakeEngine) { f.attach(of(f, "holder")) },
		"a network attached and detached": func(f *fakeEngine) {
			f.attach(of(f, "holder"))
			f.detach(of(f, "holder"))
		},
	}
	for name, change := range changes {
		for _, started := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/prepared", true: "/running"}[started], func(t *testing.T) {
				t.Parallel()
				f := newFake(t)
				// Only the change without an event waits for a read-back.
				interval := time.Hour
				if strings.HasSuffix(name, "without an event") {
					interval = 20 * time.Millisecond
				}
				in := prepare(t, socketPlatform(t, f, WithCheckInterval(interval)), socketLaunch("a"))
				if started {
					if err := in.Start(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				f.locked(func() { change(f) })
				waitBroken(t, in)
				f.locked(func() {
					if c := of(f, "workload"); c != nil && c.status == "running" {
						t.Error("the workload still runs")
					}
					if !started && len(f.started) > 0 {
						t.Error("the workload was started")
					}
				})
			})
		}
	}
}

// A volume that the image declares where the socket is mounted must not turn
// out to be the socket's.
func TestSocketRelayVolumeOfImage(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.changeImage(workImage, func(img *imageInspect) {
		img.Config.Volumes = map[string]struct{}{socketDir: {}}
	})
	p := socketPlatform(t, f)
	// The control: a volume of the engine's own at that path is accepted.
	prepare(t, p, socketLaunch("a"))
	f.locked(func() {
		f.tamper = func(role string, o any) {
			c, ok := o.(*containerInspect)
			if !ok || role != "workload" {
				return
			}
			for i := range c.Mounts {
				if c.Mounts[i].Destination == socketDir {
					c.Mounts[i].Name = strings.TrimSuffix(strings.TrimPrefix(c.Name, "/"), "-workload") + "-sock"
				}
			}
		}
	})
	_, err := p.Prepare(t.Context(), socketLaunch("b"))
	wantRefused(t, err, isolation.NoHost)
}

// The host is tried at its address on the preflight's own network, so an uplink
// without a gateway address takes nothing away.
func TestSocketRelayUplinkWithoutGateway(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.locked(func() { f.networks["bridge"].spec.IPAM.Config[0].Gateway = "" })
	in := prepare(t, socketPlatform(t, f), socketLaunch("a"))
	for _, finding := range in.Report().Findings {
		if finding.Guarantee == isolation.NoHost && slices.Contains(finding.Probes, "bound_udp") {
			return
		}
	}
	t.Error("the host was not tried")
}

// Without the option nothing is said about a pipe.
func TestNoPipeWarningByDefault(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.locked(func() { f.info.MemoryLimit, f.info.SwapLimit = false, false })
	var logs syncBuffer
	prepare(t, f.platform(t, WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))), testLaunch("a"))
	if strings.Contains(logs.String(), "memory of a pipe") {
		t.Error(logs.String())
	}
}
