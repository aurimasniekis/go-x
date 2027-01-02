//go:build integration && linux && (amd64 || arm64)

// The tests of this file need an engine that they can break: one of their own,
// in a privileged container that they create and remove. Its host, which is
// the container, has rp_filter 0, and its containers have no AppArmor
// profile. They run with a
// rootful engine only, as on a hosted runner, and with make integration.
package docker_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/docker"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// output runs a command in a container with the engine's default settings and
// returns what it wrote.
func (e *env) output(t *testing.T, network string, command ...string) string {
	t.Helper()
	name := fmt.Sprintf("%s-test-%d", e.prefix, victims.Add(1))
	spec := map[string]any{
		"Image": e.alpine, "Entrypoint": command, "User": "0:0", "HostConfig": map[string]any{"NetworkMode": network},
	}
	if status := e.proxy.call(t, http.MethodPost, "/containers/create", url.Values{"name": {name}}, spec, nil); status != http.StatusCreated {
		t.Fatalf("create: status %d", status)
	}
	defer e.remove(t, "container", name)
	if status := e.proxy.call(t, http.MethodPost, "/containers/"+name+"/start", nil, nil, nil); status != http.StatusNoContent {
		t.Fatalf("start %v: status %d", command, status)
	}
	e.proxy.call(t, http.MethodPost, "/containers/"+name+"/wait", nil, nil, nil)
	return (&victim{e: e, name: name}).logs(t)
}

// disposable is an engine in a container of another engine.
type disposable struct {
	*env
	outer     *env
	container string
	address   netip.Addr // of the container, on the network of the outer engine
}

// The supervisor starts the daemon again when it ends, with the flags of
// /tmp/flags, and not while /tmp/hold exists. Saying that there is no TLS
// spares the daemon's deliberate delay before it listens without.
const supervisor = `while true; do
	while [ -e /tmp/hold ]; do sleep 0.2; done
	dockerd-entrypoint.sh --tls=false $(cat /tmp/flags 2>/dev/null)
	sleep 0.5
done`

func newDisposable(t *testing.T) *disposable {
	t.Helper()
	image := os.Getenv("DOCKER_DIND_IMAGE")
	if image == "" {
		t.Skip("DOCKER_DIND_IMAGE is not set: make integration sets it")
	}
	outer := newEnv(t)
	if outer.rootless {
		t.Skip("an engine in a container needs a rootful engine")
	}
	network, ok := outer.network(t, "engine", map[string]any{})
	if !ok {
		t.Fatal("no network for the engine")
	}
	var inspected struct {
		IPAM struct{ Config []struct{ Gateway string } }
	}
	outer.proxy.call(t, http.MethodGet, "/networks/"+network, nil, nil, &inspected)
	gatewayIP := netip.MustParseAddr(inspected.IPAM.Config[0].Gateway)

	d := &disposable{outer: outer, container: outer.prefix + "-test-engine"}
	spec := map[string]any{
		// The engine takes itself to be in a container and then gives its
		// containers no AppArmor profile, also where it lists AppArmor as
		// enabled, as 29.10.2 does; the privileged one that it runs in has none.
		"Image": image, "Env": []string{"DOCKER_TLS_CERTDIR=", "container=docker"},
		"Entrypoint": []string{"sh", "-c", supervisor},
		"HostConfig": map[string]any{
			"Privileged": true, "NetworkMode": network,
			"Sysctls": map[string]string{"net.ipv4.conf.all.rp_filter": "0", "net.ipv4.conf.default.rp_filter": "0"},
		},
	}
	status := outer.proxy.call(t, http.MethodPost, "/containers/create", url.Values{"name": {d.container}}, spec, nil)
	if status != http.StatusCreated {
		t.Fatalf("create the engine: status %d", status)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log((&victim{e: outer, name: d.container}).logs(t))
		}
		outer.remove(t, "container", d.container)
	})
	if status := outer.proxy.call(t, http.MethodPost, "/containers/"+d.container+"/start", nil, nil, nil); status != http.StatusNoContent {
		t.Fatalf("start the engine: status %d", status)
	}
	d.address = outer.addresses(t, d.container)[0]
	d.waitUp(t)

	// The images of the tests, without a registry.
	tagged := outer.prefix + "-alpine"
	status = outer.proxy.call(t, http.MethodPost, "/images/"+outer.alpine+"/tag", url.Values{"repo": {tagged}, "tag": {"1"}}, nil, nil)
	if status != http.StatusCreated {
		t.Fatalf("tag: status %d", status)
	}
	var archive []byte
	outer.proxy.call(t, http.MethodGet, "/images/"+tagged+":1/get", nil, nil, &archive)

	// Removed before the engine that it runs on.
	inner := &env{prefix: newPrefix(), alpine: tagged + ":1"}
	inner.proxy = newProxy(t, "tcp", netip.AddrPortFrom(d.address, 2375).String())
	if status := inner.proxy.call(t, http.MethodPost, "/images/load", nil, archive, nil); status != http.StatusOK {
		t.Fatalf("load: status %d", status)
	}
	inner.connect(t, gatewayIP)
	inner.opts = []docker.Option{docker.WithAcceptReached(isolation.NoHost)}
	d.env = inner
	return d
}

// waitUp waits for the daemon to answer.
func (d *disposable) waitUp(t *testing.T) {
	t.Helper()
	base := "http://" + netip.AddrPortFrom(d.address, 2375).String()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		status, err := request(base, http.MethodGet, "/info", nil, nil, nil)
		if err == nil && status == http.StatusOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the engine does not answer: %d, %v", status, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// shell runs a script in the container of the engine.
func (d *disposable) shell(t *testing.T, script string) string {
	t.Helper()
	var created struct{ Id string }
	exec := map[string]any{"Cmd": []string{"sh", "-c", script}, "AttachStdout": true, "AttachStderr": true}
	status := d.outer.proxy.call(t, http.MethodPost, "/containers/"+d.container+"/exec", nil, exec, &created)
	if status != http.StatusCreated {
		t.Fatalf("exec: status %d", status)
	}
	var raw []byte
	d.outer.proxy.call(t, http.MethodPost, "/exec/"+created.Id+"/start", nil, map[string]any{"Detach": false}, &raw)
	return demux(raw)
}

const killDaemon = `touch /tmp/hold; kill -9 "$(cat /var/run/docker.pid)"`

// restart starts the daemon again with other flags.
func (d *disposable) restart(t *testing.T, flags string) {
	t.Helper()
	d.shell(t, "echo '"+flags+"' > /tmp/flags; "+killDaemon)
	time.Sleep(time.Second)
	d.shell(t, "rm /tmp/hold")
	d.waitUp(t)
}

// The disposable engine: an engine whose containers have no AppArmor profile
// and whose host answers ARP for every of its addresses. Since that host is
// reached, its platforms accept that.
func TestIntegrationDisposableEngine(t *testing.T) {
	d := newDisposable(t)
	d.record(t)
	var info struct{ SecurityOptions []string }
	d.proxy.call(t, http.MethodGet, "/info", nil, nil, &info)
	// What it lists says nothing of its containers, which are checked below.
	t.Log("security options:", info.SecurityOptions)
	t.Run("vsock", func(t *testing.T) {
		// Nothing but seccomp is at work: a container of the platform has no
		// AppArmor profile.
		if got := d.output(t, "none", "cat", "/proc/self/attr/current"); strings.Contains(got, "docker-default") {
			t.Errorf("a container of this engine has the profile %q", got)
		}
		// The control: under Docker's own profile, on this engine, seccomp
		// lets socketcall open the socket; at most the kernel refuses it.
		thirtyTwo, _ := vsockPrograms(t)
		control := d.program(t, thirtyTwo)
		t.Log("control:", control)
		if strings.Contains(control, "32-socketcall-vsock: function not implemented") ||
			strings.Contains(control, "32-socketcall-vsock: operation not permitted") ||
			!strings.Contains(control, "32-socketcall-vsock") {
			t.Error("control: Docker's profile refuses socketcall here, so this shows nothing")
		}
		noVsock(t, d.env)
	})
	t.Run("host_interface", d.hostInterface)
	t.Run("bound_sockets", d.boundSockets)
	t.Run("no_network", d.noNetwork)
	t.Run("metadata", d.metadata)
	t.Run("socket_relay", d.socketRelay)
	t.Run("kill", func(t *testing.T) { d.kill(t, false) })
	t.Run("kill_live_restore", func(t *testing.T) { d.kill(t, true) })
}

// program runs a program in a container with the engine's default settings and
// returns what it wrote.
func (d *disposable) program(t *testing.T, content []byte) string {
	t.Helper()
	name := fmt.Sprintf("%s-test-%d", d.prefix, victims.Add(1))
	spec := map[string]any{"Image": d.alpine, "Entrypoint": []string{"/program"}}
	if status := d.proxy.call(t, http.MethodPost, "/containers/create", url.Values{"name": {name}}, spec, nil); status != http.StatusCreated {
		t.Fatalf("create: status %d", status)
	}
	t.Cleanup(func() { d.remove(t, "container", name) })
	d.proxy.call(t, http.MethodPut, "/containers/"+name+"/archive", url.Values{"path": {"/"}},
		archiveOf("program", content), nil)
	if status := d.proxy.call(t, http.MethodPost, "/containers/"+name+"/start", nil, nil, nil); status != http.StatusNoContent {
		t.Fatalf("start: status %d", status)
	}
	d.proxy.call(t, http.MethodPost, "/containers/"+name+"/wait", nil, nil, nil)
	return (&victim{e: d.env, name: name}).logs(t)
}

// listener starts a listener in the network namespace of the engine's
// host.
func (d *disposable) listener(t *testing.T) (*victim, []netip.Addr) {
	t.Helper()
	server := d.env.container(t, "host", "listen")
	server.wait(t, "LISTENING")
	return server, []netip.Addr{d.bridgeIP, d.address}
}

// hostInterface logs the settings of the host's side of a workload's network.
func (d *disposable) hostInterface(t *testing.T) {
	in, err := d.platform(t).Prepare(t.Context(), d.launch("interface", d.alpine, "sleep", "600"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	t.Log(d.shell(t, "cd /proc/sys/net; for i in ipv4/conf/br-*; do echo $i rp_filter $(cat $i/rp_filter); done;"+
		" for i in ipv6/conf/br-*; do echo $i disable_ipv6 $(cat $i/disable_ipv6); done"))
}

// A socket that is bound to the interface reaches the engine's host by UDP
// where rp_filter is 0 there, though the workload has no route. The preflight
// tries it and reports network.no_host missing.
func (d *disposable) boundSockets(t *testing.T) {
	server, addresses := d.listener(t)
	var targets []string
	for _, a := range addresses {
		for _, port := range []uint16{53, 9000} {
			targets = append(targets, netip.AddrPortFrom(a, port).String())
		}
	}
	// The control: an ordinary container arrives.
	d.env.container(t, "bridge", "bound", targets[1]).wait(t, "DONE")
	server.wait(t, "RECEIVED bound "+targets[1])
	before := strings.Count(server.logs(t), "RECEIVED")

	// Without WithAcceptReached, the waiver of the profile does not help.
	strict := *d.env
	strict.opts = nil
	_, err := strict.platform(t).Validate(t.Context(), allowed())
	wantNoHostRefused(t, err)
	_, _, err = attempt(t.Context(), strict.platform(t), d.attackLaunch(t, "bound", "bound", targets))
	wantNoHostRefused(t, err)
	p := d.platform(t)
	report, err := p.Validate(t.Context(), allowed())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range report.Findings {
		if f.Guarantee == isolation.NoHost {
			t.Log(f.Level, f.Probes, f.Detail)
			// This engine's host answers for its addresses, and the
			// probe with a bound socket has to find that.
			if f.Level != isolation.Missing {
				t.Errorf("network.no_host is %s, want missing", f.Level)
			}
		}
	}
	code, out := run(t, p, d.attackLaunch(t, "bound", "bound", targets))
	t.Log("exit code", code, out)
	time.Sleep(time.Second)
	received := server.logs(t)
	t.Log(received)
	// What the report says is missing does happen: if this no longer arrives,
	// the report and the documentation are to be changed.
	if strings.Count(received, "RECEIVED") == before {
		t.Error("nothing arrived from bound sockets: the gap is not reproduced")
	}
}

// Without a network the host with rp_filter 0 is not reached, also not at a
// metadata address that it holds: no_host holds without a waiver.
func (d *disposable) noNetwork(t *testing.T) {
	d.shell(t, "ip addr add 169.254.169.254/32 dev lo")
	defer d.shell(t, "ip addr del 169.254.169.254/32 dev lo")
	server, addresses := d.listener(t)
	neighbor := d.env.container(t, "bridge", "listen")
	neighbor.wait(t, "LISTENING")
	addresses = append(addresses, netip.MustParseAddr("169.254.169.254"), d.addresses(t, neighbor.name)[0])
	targets := append(targetsFor(9000, addresses...), "tcp:"+d.gateway.address.String())

	strict := *d.env
	strict.opts = nil
	p := strict.platform(t)
	report, err := p.ValidateNoNetwork(t.Context(), isolation.Profile{})
	if err != nil || !report.NoNetwork {
		t.Fatalf("ValidateNoNetwork = %+v, %v", report, err)
	}
	d.env.noNetworkAttack(t, p, "no-network", targets)
	before := server.logs(t)

	// Nor by a socket that is bound to an interface, of which there is none.
	bound := []string{netip.AddrPortFrom(d.bridgeIP, 9000).String(), netip.AddrPortFrom(d.address, 53).String()}
	_, out := runOffline(t, p, offline(d.attackLaunch(t, "no-network-bound", "bound", bound)))
	t.Log(out)
	for _, target := range bound {
		if !strings.Contains(out, "DENIED bound "+target) && !strings.Contains(out, "FAILED bound "+target) {
			t.Errorf("a datagram to %s was sent", target)
		}
	}
	time.Sleep(time.Second)
	if now := server.logs(t); now != before {
		t.Errorf("the host received something: %s", strings.TrimPrefix(now, before))
	}
}

// With WithSocketRelay the host with rp_filter 0 is not reached, also not at a
// metadata address that it holds: no_host holds without a waiver. A killed
// daemon breaks such a workload too.
func (d *disposable) socketRelay(t *testing.T) {
	d.shell(t, "ip addr add 169.254.169.254/32 dev lo")
	defer d.shell(t, "ip addr del 169.254.169.254/32 dev lo")
	server, addresses := d.listener(t)
	strict := *d.env
	strict.opts = nil
	strict.useSocketRelay()
	report, err := strict.platform(t).Validate(t.Context(), isolation.Profile{})
	if err != nil {
		t.Fatal(err, report)
	}
	for _, f := range report.Findings {
		if f.Guarantee == isolation.NoHost && f.Level != isolation.Enforced {
			t.Errorf("network.no_host is %s: %s", f.Level, f.Detail)
		}
	}
	before := server.logs(t)
	targets := targetsFor(9000, append(addresses, netip.MustParseAddr("169.254.169.254"))...)
	_, out := run(t, strict.platform(t), strict.attackLaunch(t, "socket-attack", "attack", targets))
	t.Log(out)
	for _, target := range targets {
		if !strings.Contains(out, "DENIED "+target) {
			t.Errorf("%s was not denied", target)
		}
	}
	time.Sleep(time.Second)
	if now := server.logs(t); now != before {
		t.Errorf("the host received something: %s", strings.TrimPrefix(now, before))
	}
	inner := *d
	inner.env = &strict
	inner.kill(t, false)
}

func wantNoHostRefused(t *testing.T, err error) {
	t.Helper()
	refused, ok := errors.AsType[*isolation.RefusedError](err)
	if !ok || !slices.ContainsFunc(refused.Problems, func(p isolation.Problem) bool { return p.Guarantee == isolation.NoHost }) {
		t.Fatalf("error = %v, want a refusal of %s", err, isolation.NoHost)
	}
}

// A metadata server at the host of the engine. Where the host answers a bound
// socket, as this one does, the launch is refused; with that waived, the
// metadata server is still not reached by any ordinary connection or datagram.
func (d *disposable) metadata(t *testing.T) {
	d.shell(t, "ip addr add 169.254.169.254/32 dev lo")
	defer d.shell(t, "ip addr del 169.254.169.254/32 dev lo")
	server, _ := d.listener(t)
	metadata := netip.MustParseAddr("169.254.169.254")
	targets := append(targetsFor(9000, metadata, d.bridgeIP, d.address), targetsFor(53, metadata)...)
	control := d.env.container(t, "bridge", "attack", targets[0]).wait(t, "DONE")
	if !strings.Contains(control, "GOT "+targets[0]) {
		t.Fatalf("control: the metadata server is not reached: %s", control)
	}
	l := d.attackLaunch(t, "metadata", "attack", targets)
	_, err := d.platform(t).Prepare(t.Context(), l)
	refused, ok := errors.AsType[*isolation.RefusedError](err)
	if !ok || !slices.ContainsFunc(refused.Problems, func(p isolation.Problem) bool { return p.Guarantee == isolation.NoMetadata }) {
		t.Fatalf("Prepare = %v, want a refusal of %s", err, isolation.NoMetadata)
	}
	l.Profile.Waive[isolation.NoMetadata] = "the test looks at the ordinary ways"
	received := server.logs(t)
	code, out := run(t, d.platform(t, docker.WithAcceptReached(isolation.NoMetadata)), l)
	t.Log("exit code", code, out)
	for _, target := range targets {
		if !strings.Contains(out, "DENIED "+target) {
			t.Errorf("%s was not denied", target)
		}
	}
	if now := server.logs(t); now != received {
		t.Errorf("the metadata server received something: %s", strings.TrimPrefix(now, received))
	}
}

// The daemon is killed while a workload runs: the isolation counts as broken,
// and the workload does not run once the daemon is back.
func (d *disposable) kill(t *testing.T, liveRestore bool) {
	flags := ""
	if liveRestore {
		flags = "--live-restore"
	}
	d.restart(t, flags)
	p := d.platform(t, docker.WithCheckInterval(time.Second), docker.WithCallTimeout(20*time.Second))
	in, err := p.Prepare(t.Context(), d.launch("killed", d.alpine, "sleep", "600"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	const running = "pgrep -fx 'sleep 600' || true"
	if d.shell(t, running) == "" {
		t.Fatal("the workload's process is not seen")
	}

	d.shell(t, killDaemon)
	select {
	case <-in.Broken():
	case <-time.After(time.Minute):
		t.Fatal("not broken")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	_, err = in.Wait(ctx)
	t.Log("wait:", err)
	if !errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %v", err)
	}
	alive := d.shell(t, running) != ""
	t.Log("the process runs while the daemon is away:", alive)
	if liveRestore && !alive {
		t.Error("the process ended with the daemon: live-restore was not tested")
	}

	d.shell(t, "rm /tmp/hold")
	d.waitUp(t)
	deadline := time.Now().Add(2 * time.Minute)
	for d.shell(t, running) != "" {
		if time.Now().After(deadline) {
			t.Fatal("the workload still runs after the daemon is back")
		}
		time.Sleep(time.Second)
	}
	if err := in.Close(context.Background()); err != nil {
		t.Error(err)
	}
	for _, o := range d.objects(t) {
		t.Errorf("left %s %s", o.kind, o.Name)
	}
}
