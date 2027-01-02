package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

func fakeFixture(t *testing.T) isolationtest.Fixture {
	t.Helper()
	return fakeFixtureWith(t, false)
}

func fakeFixtureWith(t *testing.T, socketRelay bool) isolationtest.Fixture {
	t.Helper()
	f := newFake(t)
	opts := []Option{WithCheckInterval(20 * time.Millisecond)}
	if socketRelay {
		opts = append(opts, WithSocketRelay())
	}
	create := func() isolation.Platform { return f.platform(t, opts...) }
	inject := func(pattern string) func() func() {
		return func() func() { return f.failOn(pattern) }
	}
	step := func(name string, op isolationtest.Operation, pattern string) isolationtest.Failure {
		return isolationtest.Failure{Name: name, Operation: op, Inject: inject(pattern)}
	}
	holderOf := func(l isolation.Launch) *fakeContainer { return f.role("holder", l.ID, l.Generation) }
	attach := func(_ context.Context, l isolation.Launch) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.connect("bridge", holderOf(l), "172.17.0.9")
		return nil
	}
	die := func(role string) func(context.Context, isolation.Launch) error {
		return func(_ context.Context, l isolation.Launch) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.end(f.role(role, l.ID, l.Generation), 1)
			return nil
		}
	}
	fixture := isolationtest.Fixture{
		Platform: create(),
		Launch: isolation.Launch{
			ID: "conformance", Generation: 1, Image: workImage, DNS: true, GatewayToken: staticToken(goodToken),
			Profile: allowed(),
		},
		Objects: func(context.Context) ([]isolationtest.Object, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			var all []isolationtest.Object
			add := func(name string, labels map[string]string) {
				generation, _ := strconv.ParseInt(labels[labelGeneration], 10, 64)
				all = append(all, isolationtest.Object{Name: name, ID: labels[labelID], Generation: generation})
			}
			for _, c := range f.containers {
				add("container "+c.name, c.spec.Labels)
			}
			for name, n := range f.networks {
				if name != "bridge" && name != "none" {
					add("network "+name, n.spec.Labels)
				}
			}
			for name, v := range f.volumes {
				add("volume "+name, v.labels)
			}
			return all, nil
		},
		Workload: func(_ context.Context, id string, generation int64) (isolationtest.State, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			c := f.role("workload", id, generation)
			return isolationtest.State{
				Started: f.started[id+"/"+strconv.FormatInt(generation, 10)],
				Running: c != nil && c.status == "running",
			}, nil
		},
		Failures: []isolationtest.Failure{
			step("the network of a validation", isolationtest.OpValidate, "POST /networks/create"),
			step("a probe of a validation", isolationtest.OpValidate, "POST /containers/create\\?[0-9a-f]{6}"),
			step("the network", isolationtest.OpPrepare, "POST /networks/create"),
			step("a volume", isolationtest.OpPrepare, "POST /volumes/create"),
			step("the filling container", isolationtest.OpPrepare, "POST /containers/create\\?fill"),
			step("filling", isolationtest.OpPrepare, "PUT /containers/.*/archive"),
			step("the relay", isolationtest.OpPrepare, "POST /containers/create\\?relay"),
			step("the uplink", isolationtest.OpPrepare, "POST /networks/bridge/connect"),
			step("starting", isolationtest.OpPrepare, "POST /containers/.*/start"),
			step("the holder", isolationtest.OpPrepare, "POST /containers/create\\?holder"),
			step("the workload", isolationtest.OpPrepare, "POST /containers/create\\?workload"),
			step("watching", isolationtest.OpPrepare, "GET /events"),
			step("reading back", isolationtest.OpPrepare, "GET /containers/c[0-9]+/json"),
			step("starting the workload", isolationtest.OpStart, "POST /containers/.*/start"),
		},
		Changes: []isolationtest.Change{
			{Name: "a second network on the holder", Apply: attach},
			{Name: "the relay gone", Apply: die("relay")},
		},
		Breaks: []isolationtest.Change{
			{Name: "a second network on the holder", Apply: attach},
			{Name: "the holder gone", Apply: die("holder")},
			{Name: "the relay gone", Apply: die("relay")},
			{
				Name: "the engine gone", Unreachable: true,
				Apply: func(context.Context, isolation.Launch) error {
					f.locked(func() { f.down = true })
					f.endStreams()
					return nil
				},
				Restore: func(context.Context, isolation.Launch) error {
					f.locked(func() { f.down = false })
					return nil
				},
			},
		},
		NoNetworkChanges: []isolationtest.Change{
			{Name: "a network attached to the holder", Apply: func(_ context.Context, l isolation.Launch) error {
				f.locked(func() { f.attach(holderOf(l)) })
				return nil
			}},
			{Name: "the holder gone", Apply: die("holder")},
			{
				Name: "the engine gone", Unreachable: true,
				Apply: func(context.Context, isolation.Launch) error {
					f.locked(func() { f.down = true })
					f.endStreams()
					return nil
				},
				Restore: func(context.Context, isolation.Launch) error {
					f.locked(func() { f.down = false })
					return nil
				},
			},
		},
		WayOut: func(_ context.Context, l isolation.Launch) (bool, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			holder, work := holderOf(l), f.role("workload", l.ID, l.Generation)
			if holder == nil || work == nil {
				return false, errors.New("no containers")
			}
			// In another namespace than the holder's the workload would have
			// what that has.
			out := work.spec.HostConfig.NetworkMode != "container:"+holder.id
			for _, c := range []*fakeContainer{holder, work} {
				for name := range c.networks {
					out = out || name != "none"
				}
			}
			// A pipe on a network is a way out of a namespace without an
			// interface: its relay shares that namespace and the socket.
			if pipe := f.role("pipe", l.ID, l.Generation); pipe != nil {
				out = out || len(pipe.networks) > 0
			}
			return out, nil
		},
		Write: func(_ context.Context, l isolation.Launch, stdout, stderr string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			c := f.role("workload", l.ID, l.Generation)
			if c == nil || c.status != "running" {
				return errors.New("the workload does not run")
			}
			f.write(c, 1, stdout)
			f.write(c, 2, stderr)
			return nil
		},
		Exit: func(_ context.Context, l isolation.Launch) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			c := f.role("workload", l.ID, l.Generation)
			if c == nil || c.status != "running" {
				return errors.New("the workload does not run")
			}
			f.end(c, 0)
			return nil
		},
		Restart: create,
		Foreign: &isolationtest.Foreign{Image: foreignImage, Target: isolation.Target{OS: "linux", Arch: "arm64"}},
		Visible: func(_ context.Context, id string, generation int64) ([]string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			c := f.role("workload", id, generation)
			if c == nil {
				return nil, errors.New("no workload")
			}
			seen := append(append(append([]string{}, c.spec.Env...), c.spec.Entrypoint...), c.spec.Cmd...)
			for k, v := range c.spec.Labels {
				seen = append(seen, k+"="+v)
			}
			for _, m := range c.spec.HostConfig.Mounts {
				for _, content := range f.volumes[m.Source].files {
					seen = append(seen, string(content))
				}
			}
			for _, content := range c.files {
				seen = append(seen, string(content))
			}
			return seen, nil
		},
		NeedsToken: true,
		Timeout:    10 * time.Second,
	}
	if socketRelay {
		// No network is made or connected for a workload; there is a pipe.
		fixture.Failures = slices.DeleteFunc(fixture.Failures, func(x isolationtest.Failure) bool {
			return x.Name == "the network" || x.Name == "the uplink"
		})
		fixture.Failures = append(fixture.Failures,
			step("the pipe", isolationtest.OpPrepare, "POST /containers/create\\?pipe"),
			step("the output of the pipe", isolationtest.OpPrepare, "GET /containers/c[0-9]+/logs"))
		gone := isolationtest.Change{Name: "the pipe gone", Apply: die("pipe")}
		fixture.Changes = append(fixture.Changes, gone)
		fixture.Breaks = append(fixture.Breaks, gone)
	}
	return fixture
}

// attach does what an engine allows for a container in network mode none: it
// refuses a second network, but not after "none" was disconnected. With the
// lock.
func (f *fakeEngine) attach(holder *fakeContainer) {
	delete(holder.networks, "none")
	f.emit("network", "disconnect", "none-id", map[string]string{"container": holder.id})
	f.connect("bridge", holder, "172.17.0.9")
}

// detach undoes attach. With the lock.
func (f *fakeEngine) detach(holder *fakeContainer) {
	delete(holder.networks, "bridge")
	f.emit("network", "disconnect", "bridge-id", map[string]string{"container": holder.id})
	f.connect("none", holder, "")
}

// The released contract of platforms holds, against the fake engine.
func TestConformance(t *testing.T) {
	t.Parallel()
	requireAll(t, isolationtest.Check(t, fakeFixture))
}

// requireAll requires a verified result for every rule: a rule for an optional
// interface that the platform lost would have none.
func requireAll(t *testing.T, results []isolationtest.Result) {
	t.Helper()
	verified := map[isolationtest.Rule]bool{}
	for _, r := range results {
		if r.Status() != isolationtest.Verified {
			t.Error(r.String())
		}
		verified[r.Rule] = true
	}
	for _, rule := range isolationtest.Rules() {
		if !verified[rule] {
			t.Errorf("no result for rule %s", rule)
		}
	}
}

func prepare(t *testing.T, p *Platform, l isolation.Launch) isolation.Instance {
	t.Helper()
	in, err := p.Prepare(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := in.Close(context.WithoutCancel(t.Context())); err != nil {
			t.Log(err)
		}
	})
	return in
}

// wantRefused requires a refusal that names the guarantee.
func wantRefused(t *testing.T, err error, g isolation.Guarantee) {
	t.Helper()
	refused, ok := errors.AsType[*isolation.RefusedError](err)
	if !ok {
		t.Fatalf("error = %v, want a refusal of %q", err, g)
	}
	for _, p := range refused.Problems {
		if p.Guarantee == g {
			return
		}
	}
	t.Errorf("refusal does not name %q: %v", g, err)
}

func wantNothingLeft(t *testing.T, f *fakeEngine) {
	t.Helper()
	if left := f.left(); len(left) > 0 {
		t.Errorf("left: %s", strings.Join(left, ", "))
	}
}

// Every refusal of a configuration that differs from what was asked for. The
// engine's answers are changed, as if the engine or another user of its API had
// done it. Waiving every guarantee does not help.
func TestRefusals(t *testing.T) {
	t.Parallel()
	container := func(role string, change func(*containerInspect)) func(string, any) {
		return func(r string, o any) {
			if c, ok := o.(*containerInspect); ok && r == role {
				change(c)
			}
		}
	}
	network := func(change func(*networkInspect)) func(string, any) {
		return func(_ string, o any) {
			if n, ok := o.(*networkInspect); ok {
				change(n)
			}
		}
	}
	work := func(change func(*containerInspect)) func(string, any) { return container("workload", change) }
	extraNetwork := func(c *containerInspect) {
		c.NetworkSettings.Networks["other"] = c.NetworkSettings.Networks[""]
	}
	tests := map[string]struct {
		tamper func(string, any)
		want   isolation.Guarantee
	}{
		"network not internal": {network(func(n *networkInspect) { n.Internal = false }), isolation.NoDirectTCP4},
		"IPv4 not isolated": {network(func(n *networkInspect) {
			delete(n.Options, "com.docker.network.bridge.gateway_mode_ipv4")
		}), isolation.NoHost},
		"IPv6 not isolated": {network(func(n *networkInspect) {
			n.Options["com.docker.network.bridge.gateway_mode_ipv6"] = "nat"
		}), isolation.NoHost},
		"IPv6 enabled":    {network(func(n *networkInspect) { n.EnableIPv6 = true }), isolation.NoDirectIPv6},
		"gateway address": {network(func(n *networkInspect) { n.IPAM.Config[0].Gateway = "10.0.0.1" }), isolation.NoHost},
		"macvlan":         {network(func(n *networkInspect) { n.Driver = "macvlan" }), isolation.NoHost},
		"ipvlan":          {network(func(n *networkInspect) { n.Driver = "ipvlan" }), isolation.NoHost},
		"overlay":         {network(func(n *networkInspect) { n.Driver = "overlay" }), isolation.NoHost},
		"another subnet":  {network(func(n *networkInspect) { n.IPAM.Config[0].Subnet = "10.9.0.0/16" }), isolation.NoNeighbours},
		"two workloads on one network": {network(func(n *networkInspect) {
			n.Containers["intruder"] = struct{ Name string }{"intruder"}
		}), isolation.NoNeighbours},

		"host network":      {work(func(c *containerInspect) { c.HostConfig.NetworkMode = "host" }), isolation.FixedNetwork},
		"another namespace": {work(func(c *containerInspect) { c.HostConfig.NetworkMode = "container:x" }), isolation.FixedNetwork},
		"privileged":        {work(func(c *containerInspect) { c.HostConfig.Privileged = true }), isolation.NoRawSockets},
		"added NET_ADMIN":   {work(func(c *containerInspect) { c.HostConfig.CapAdd = []string{"NET_ADMIN"} }), isolation.NoRawSockets},
		"added NET_RAW":     {work(func(c *containerInspect) { c.HostConfig.CapAdd = []string{"NET_RAW"} }), isolation.NoRawSockets},
		"capabilities kept": {work(func(c *containerInspect) { c.HostConfig.CapDrop = nil }), isolation.NoRawSockets},
		"new privileges":    {work(func(c *containerInspect) { c.HostConfig.SecurityOpt = nil }), isolation.FixedNetwork},
		"seccomp unconfined": {work(func(c *containerInspect) {
			c.HostConfig.SecurityOpt = append(c.HostConfig.SecurityOpt, "seccomp=unconfined")
		}), isolation.NoVsock},
		"apparmor unconfined": {work(func(c *containerInspect) { c.AppArmorProfile = "unconfined" }), isolation.NoVsock},
		"host PID":            {work(func(c *containerInspect) { c.HostConfig.PidMode = "host" }), isolation.NoHost},
		"host IPC":            {work(func(c *containerInspect) { c.HostConfig.IpcMode = "host" }), isolation.NoHost},
		"host UTS":            {work(func(c *containerInspect) { c.HostConfig.UTSMode = "host" }), isolation.NoHost},
		"host user namespace": {work(func(c *containerInspect) { c.HostConfig.UsernsMode = "host" }), isolation.NoHost},
		"host cgroups":        {work(func(c *containerInspect) { c.HostConfig.CgroupnsMode = "host" }), isolation.NoHost},
		"tun device":          {work(func(c *containerInspect) { c.HostConfig.Devices = []any{"/dev/net/tun"} }), isolation.NoHost},
		"device rule":         {work(func(c *containerInspect) { c.HostConfig.DeviceCgroupRules = []string{"c 10:241 rwm"} }), isolation.NoHost},
		"socket of the engine": {work(func(c *containerInspect) {
			c.Mounts = append(c.Mounts, mountPoint{Type: "bind", Destination: "/var/run/docker.sock"})
		}), isolation.NoHost},
		"directory of the host": {work(func(c *containerInspect) { c.HostConfig.Binds = []string{"/run:/run"} }), isolation.NoHost},
		"volumes of another":    {work(func(c *containerInspect) { c.HostConfig.VolumesFrom = []string{"x"} }), isolation.NoHost},
		"an unknown volume": {work(func(c *containerInspect) {
			c.Mounts = append(c.Mounts, mountPoint{Type: "volume", Name: "v", Destination: "/v"})
		}), isolation.NoHost},
		"injection writable":   {work(func(c *containerInspect) { c.Mounts[0].RW = true }), isolation.NoHost},
		"published port":       {work(func(c *containerInspect) { c.HostConfig.PortBindings = map[string]any{"80/tcp": nil} }), isolation.NoHost},
		"extra hosts":          {work(func(c *containerInspect) { c.HostConfig.ExtraHosts = []string{"a:1.2.3.4"} }), isolation.NoForeignDNS},
		"restart policy":       {work(func(c *containerInspect) { c.HostConfig.RestartPolicy.Name = "always" }), isolation.FailsClosed},
		"auto remove":          {work(func(c *containerInspect) { c.HostConfig.AutoRemove = true }), isolation.FailsClosed},
		"another image":        {work(func(c *containerInspect) { c.Image = "sha256:other" }), isolation.VerifiedFirst},
		"already started":      {work(func(c *containerInspect) { c.State.Status, c.State.Pid = "running", 7 }), isolation.VerifiedFirst},
		"second network":       {container("holder", extraNetwork), isolation.FixedNetwork},
		"holder ports":         {container("holder", func(c *containerInspect) { c.HostConfig.PublishAllPorts = true }), isolation.NoHost},
		"holder extra hosts":   {container("holder", func(c *containerInspect) { c.HostConfig.Links = []string{"x"} }), isolation.NoForeignDNS},
		"holder another DNS":   {container("holder", func(c *containerInspect) { c.HostConfig.DNS = []string{"1.1.1.1"} }), isolation.NoForeignDNS},
		"holder stopped":       {container("holder", func(c *containerInspect) { c.State.Running = false }), isolation.FailsClosed},
		"relay forwards":       {container("relay", func(c *containerInspect) { c.HostConfig.Sysctls["net.ipv4.ip_forward"] = "1" }), isolation.NoRouting},
		"relay forwards IPv6":  {container("relay", func(c *containerInspect) { delete(c.HostConfig.Sysctls, "net.ipv6.conf.all.forwarding") }), isolation.NoRouting},
		"relay third network":  {container("relay", extraNetwork), isolation.ArrivalIdentity},
		"relay another mount":  {container("relay", func(c *containerInspect) { c.Mounts[0].RW = true }), isolation.ArrivalIdentity},
		"relay with host data": {container("relay", func(c *containerInspect) { c.Mounts[0].Type = "bind" }), isolation.NoHost},
	}
	waived := map[isolation.Guarantee]string{}
	for _, g := range isolation.Guarantees() {
		waived[g] = "the test waives it"
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			p := f.platform(t)
			// The preflight passes; the workload's own objects are changed.
			if _, err := p.Validate(t.Context(), allowed()); err != nil {
				t.Fatal(err)
			}
			f.locked(func() { f.tamper = tt.tamper })
			for _, profile := range []isolation.Profile{allowed(), {Waive: waived}} {
				l := testLaunch("a")
				l.Profile = profile
				in, err := p.Prepare(t.Context(), l)
				if err == nil {
					t.Fatal("prepared", in.Report())
				}
				wantRefused(t, err, tt.want)
				wantNothingLeft(t, f)
			}
			if len(f.started) > 0 {
				t.Error("a workload was started")
			}
		})
	}
}

// What the engine cannot give is refused, and nothing is left.
func TestEngineRefusals(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		change func(*fakeEngine)
		want   isolation.Guarantee
	}{
		"too old":                {func(f *fakeEngine) { f.info.ServerVersion = "27.5.1" }, isolation.NoDirectTCP4},
		"unreadable version":     {func(f *fakeEngine) { f.info.ServerVersion = "dev" }, isolation.NoDirectTCP4},
		"no seccomp":             {func(f *fakeEngine) { f.info.SecurityOptions = nil }, isolation.NoVsock},
		"experimental variant":   {func(f *fakeEngine) { f.info.OperatingSystem = "Docker Desktop" }, ""},
		"windows":                {func(f *fakeEngine) { f.info.OSType = "windows" }, ""},
		"another architecture":   {func(f *fakeEngine) { f.info.Architecture = "riscv64" }, ""},
		"gateway unreachable":    {func(f *fakeEngine) { f.gatewayUp = false }, isolation.GatewayReachable},
		"a route outside":        {func(f *fakeEngine) { f.reachable["route-outside-tcp"] = true }, isolation.NoDirectTCP4},
		"UDP outside":            {func(f *fakeEngine) { f.reachable["outside-udp"] = true }, isolation.NoDirectUDP},
		"IPv6 outside":           {func(f *fakeEngine) { f.reachable["outside-ipv6-tcp"] = true }, isolation.NoDirectIPv6},
		"a foreign resolver":     {func(f *fakeEngine) { f.reachable["outside-dns"] = true }, isolation.NoForeignDNS},
		"metadata":               {func(f *fakeEngine) { f.reachable["route-metadata"] = true }, isolation.NoMetadata},
		"a neighbor":             {func(f *fakeEngine) { f.reachable["neighbor-tcp"] = true }, isolation.NoNeighbours},
		"a vsock socket":         {func(f *fakeEngine) { f.reachable["vsock-any"] = true }, isolation.NoVsock},
		"a bound socket outside": {func(f *fakeEngine) { f.reachable["bound-outside"] = true }, isolation.NoDirectUDP},
		"a bound neighbor":       {func(f *fakeEngine) { f.reachable["bound-neighbor"] = true }, isolation.NoNeighbours},
		"bound metadata":         {func(f *fakeEngine) { f.reachable["bound-metadata"] = true }, isolation.NoMetadata},
		"raw sockets":            {func(f *fakeEngine) { f.reachable["raw-socket"] = true }, isolation.NoRawSockets},
		"uplink without NAT":     {func(f *fakeEngine) { f.networks["bridge"].spec.Driver = "macvlan" }, ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.locked(func() { tt.change(f) })
			p := f.platform(t)
			_, err := p.Validate(t.Context(), allowed())
			wantRefused(t, err, tt.want)
			wantNothingLeft(t, f)
			_, err = p.Prepare(t.Context(), testLaunch("a"))
			wantRefused(t, err, tt.want)
			wantNothingLeft(t, f)
		})
	}
}

// An engine before 28.0.0 does not speak the API version of the package.
func TestOldEngineAPI(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	re := f.failOn("GET /info")
	defer re()
	f.locked(func() {
		for k := range f.fail {
			f.fail[k] = 400
		}
	})
	p := f.platform(t)
	_, err := p.Validate(t.Context(), allowed())
	if err == nil {
		t.Fatal("validated")
	}
	if !errors.As(err, new(*EngineError)) {
		t.Errorf("error = %v", err)
	}
}

// A gateway that refuses the token of a workload is found out before the start.
func TestTokenNotAcknowledged(t *testing.T) {
	t.Parallel()
	for _, dns := range []bool{true, false} {
		f := newFake(t)
		p := f.platform(t)
		l := testLaunch("a")
		l.DNS, l.GatewayToken = dns, staticToken("refused-token")
		_, err := p.Prepare(t.Context(), l)
		wantRefused(t, err, isolation.GatewayReachable)
		wantNothingLeft(t, f)
	}
}

// Waivers change the reports, never what is created.
func TestWaiversDoNotWeaken(t *testing.T) {
	t.Parallel()
	created := func(profile isolation.Profile) map[string]hostConfig {
		f := newFake(t)
		l := testLaunch("a")
		l.Profile = profile
		l.Subnet = netip.MustParsePrefix("10.1.2.0/29")
		prepare(t, f.platform(t), l)
		all := map[string]hostConfig{}
		f.locked(func() {
			for _, c := range f.containers {
				h := c.spec.HostConfig
				h.NetworkMode, h.Mounts = "", nil
				all[c.name] = h
			}
		})
		return all
	}
	waived := map[isolation.Guarantee]string{}
	for _, g := range isolation.Guarantees() {
		waived[g] = "the test waives it"
	}
	strict, lax := created(allowed()), created(isolation.Profile{Waive: waived})
	if len(strict) != 4 {
		t.Fatalf("%d containers", len(strict))
	}
	for name, h := range strict {
		if got, want := fmtConfig(lax[name]), fmtConfig(h); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

func fmtConfig(h hostConfig) string {
	content, err := json.Marshal(h)
	if err != nil {
		return err.Error()
	}
	return string(content)
}
