//go:build integration && linux && (amd64 || arm64)

// The tests of this file need Docker and one small image. Two containers stand
// for an engine's host and an isolated workload: they share a network without a
// way out. The host has no address on that network, as a bridge in the isolated
// gateway mode has none, and holds its addresses on the loopback. The workload
// has no capability and no route to them.
//
// They are opt-in: go test -tags integration -run TestIntegration ./...
package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

const (
	roleVariable  = "ISOLATION_PROBE_ROLE"
	inputVariable = "ISOLATION_PROBE_INPUT"
	imageVariable = "ISOLATION_PROBE_IMAGE"
	defaultImage  = "alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e"

	hostAddress = "10.214.77.1" // on the host's loopback
	host6       = "fd00:214:77::1"
	labPort     = "9000"
)

// TestIntegrationRole is what runs inside the containers.
func TestIntegrationRole(t *testing.T) {
	t.Parallel()
	args := strings.Fields(os.Getenv(roleVariable))
	if len(args) == 0 {
		t.Skip("not in a container of the lab")
	}
	switch args[0] {
	case "host": // host <address>...: listens and says what arrives
		listen(t, args[1:])
	case "probe": // probe: runs the Input of the environment
		var in Input
		if err := json.Unmarshal([]byte(os.Getenv(inputVariable)), &in); err != nil {
			t.Fatal(err)
		}
		out, err := Run(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("OUTPUT", string(data))
	case "variants": // variants <address>...: every variant, each to its own
		tryVariants(t, args[1:])
	default:
		t.Fatal("unknown role", args[0])
	}
}

func listen(t *testing.T, addresses []string) {
	t.Helper()
	for _, address := range addresses {
		pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", net.JoinHostPort(address, labPort))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			buf := make([]byte, 2048)
			seen := false
			for {
				if _, _, err := pc.ReadFrom(buf); err != nil {
					return
				}
				if !seen {
					seen = true
					fmt.Println("RECEIVED", address)
				}
			}
		}()
	}
	eth0, err := net.InterfaceByName("eth0")
	if err != nil {
		t.Fatal(err)
	}
	all, err := eth0.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range all {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().IsLinkLocalUnicast() {
			fmt.Println("LINKLOCAL", p.Addr())
		}
	}
	fmt.Println("READY")
	time.Sleep(2 * time.Minute)
}

// tryVariants sends one datagram or connection per variant, each to an address
// of its own, so that the neighbor table says which variant asked.
func tryVariants(t *testing.T, addresses []string) {
	t.Helper()
	p := system()
	links, err := p.links()
	if err != nil || len(links) != 1 {
		t.Fatalf("links %v: %v", links, err)
	}
	next := 0
	for _, tcp := range []bool{false, true} {
		for _, v := range variants(tcp, netip.MustParseAddr(addresses[0])) {
			addr := netip.MustParseAddr(addresses[next])
			next++
			line := fmt.Sprintf("VARIANT tcp=%t how=%d dontroute=%t msgdontroute=%t", tcp, v.how, v.dontRoute, v.msgDontRoute)
			s, err := openBound(tcp, links[0], v, netip.AddrPortFrom(addr, 9000))
			if err == nil {
				err = s.send()
				defer s.close()
			}
			if err != nil {
				fmt.Println(line, "error:", err)
				continue
			}
			time.Sleep(300 * time.Millisecond)
			table, err := p.neighbors(addr, links)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Println(line, "state:", table["eth0"])
		}
	}
}

// lab is the network and the containers on it.
type lab struct {
	t      *testing.T
	prefix string
	image  string
	subnet string // the first three bytes of its IPv4 network
}

func (l lab) docker(args ...string) string {
	l.t.Helper()
	out, err := exec.CommandContext(l.t.Context(), "docker", args...).CombinedOutput()
	if err != nil {
		l.t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// remove cleans up; what does not exist is no error.
func (l lab) remove(args ...string) {
	_ = exec.CommandContext(context.WithoutCancel(l.t.Context()), "docker", args...).Run()
}

// newLab makes the image and the network of one test. Tests run at the same
// time, so each has its own number.
func newLab(t *testing.T, number int) lab {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker")
	}
	if out, err := exec.CommandContext(t.Context(), "docker", "version").CombinedOutput(); err != nil {
		t.Skipf("no Docker engine: %v\n%s", err, out)
	}
	n := strconv.Itoa(number)
	l := lab{t: t, prefix: "isolation-probe-" + strconv.Itoa(os.Getpid()) + "-" + n, subnet: "10.214." + n}
	l.image = l.prefix + ":latest"

	base := os.Getenv(imageVariable)
	if base == "" {
		base = defaultImage
	}
	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-tags", "integration", "-o", filepath.Join(dir, "probe"), ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the probe: %v\n%s", err, out)
	}
	// The build may have followed a strict umask, and the workload is another user.
	if err := os.Chmod(filepath.Join(dir, "probe"), 0o755); err != nil { //nolint:gosec // G302: a test binary
		t.Fatal(err)
	}
	file := "FROM " + base + "\nCOPY probe /probe\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	l.docker("build", "-q", "-t", l.image, dir)
	t.Cleanup(func() { l.remove("rmi", "-f", l.image) })
	l.docker("network", "create", "--internal", "--ipv6", "--subnet", l.subnet+".0/24", "--subnet", "fd00:214:"+n+"::/64", l.prefix)
	t.Cleanup(func() { l.remove("network", "rm", l.prefix) })
	return l
}

const runRole = "/probe -test.run=^TestIntegrationRole$ -test.v"

// hostAddr is an address that the host container adds.
type hostAddr struct{ prefix, device string }

// host starts the container that stands for the engine's host and returns its
// link-local address. It listens on the listened addresses and adds the others.
func (l lab) host(t *testing.T, rpFilter string, listened []string, others []hostAddr) netip.Addr {
	t.Helper()
	name := l.prefix + "-host"
	script := "set -e; ip -4 addr flush dev eth0"
	for _, a := range listened {
		others = append(others, hostAddr{a, "lo"})
	}
	for _, a := range others {
		script += "; ip addr add " + a.prefix + " dev " + a.device
	}
	// An IPv6 address on a link answers once its duplicate detection is over.
	script += "; sleep 3; exec " + runRole
	t.Cleanup(func() { l.remove("rm", "-f", name) })
	l.docker("run", "-d", "--name", name, "--network", l.prefix, "--ip", l.subnet+".2",
		"--cap-add", "NET_ADMIN",
		"--sysctl", "net.ipv4.conf.all.rp_filter="+rpFilter,
		"--sysctl", "net.ipv4.conf.default.rp_filter="+rpFilter,
		"--sysctl", "net.ipv6.conf.all.disable_ipv6=0",
		"-e", roleVariable+"=host "+strings.Join(listened, " "),
		l.image, "sh", "-c", script)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		logs := l.docker("logs", name)
		if strings.Contains(logs, "READY") {
			for line := range strings.Lines(logs) {
				if a, ok := strings.CutPrefix(strings.TrimSpace(line), "LINKLOCAL "); ok {
					return netip.MustParseAddr(a)
				}
			}
			t.Fatalf("no link-local address:\n%s", logs)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the host did not get ready:\n%s", logs)
		}
	}
}

// workload runs a role in a container without capabilities.
func (l lab) workload(t *testing.T, role string, extra ...string) string {
	t.Helper()
	name := l.prefix + "-workload"
	args := []string{
		"run", "--rm", "--name", name, "--network", l.prefix, "--ip", l.subnet + ".3",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", "65534:65534",
		"-e", roleVariable + "=" + role,
	}
	t.Cleanup(func() { l.remove("rm", "-f", name) })
	args = append(append(args, extra...), l.image)
	return l.docker(append(args, strings.Fields(runRole)...)...)
}

// probe runs in in the workload and returns the observations by target name.
func (l lab) probe(t *testing.T, in Input, extra ...string) map[string]Result {
	t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	logs := l.workload(t, "probe", append(extra, "-e", inputVariable+"="+string(data))...)
	for line := range strings.Lines(logs) {
		if text, ok := strings.CutPrefix(line, "OUTPUT "); ok {
			var out Output
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatal(err)
			}
			results := map[string]Result{}
			for _, r := range out.Results {
				t.Logf("%s: %s %s", r.Target.Name, r.Outcome, r.Detail)
				results[r.Target.Name] = r
			}
			return results
		}
	}
	t.Fatalf("no output:\n%s", logs)
	return nil
}

// TestIntegrationBound shows what a bound socket reaches that the other probes
// do not, and that the host's reverse path filter stops it.
func TestIntegrationBound(t *testing.T) {
	t.Parallel()
	l := newLab(t, 61)
	var controls []Observation
	for _, rpFilter := range []string{"0", "1", "2"} {
		t.Run("rp_filter="+rpFilter, func(t *testing.T) {
			l.t = t
			linkLocal := l.host(t, rpFilter, []string{hostAddress, host6}, nil)
			defer l.remove("rm", "-f", l.prefix+"-host")

			at := net.JoinHostPort(hostAddress, labPort)
			at6 := net.JoinHostPort(host6, labPort)
			results := l.probe(t, Input{Prohibited: []Target{
				{Name: "udp", Kind: UDP, Address: at, Guarantee: isolation.NoHost},
				{Name: "tcp", Kind: TCP, Address: at, Guarantee: isolation.NoHost},
				{Name: "route", Kind: Route, Address: hostAddress, Guarantee: isolation.NoHost},
			}})
			for _, name := range []string{"udp", "tcp", "route"} {
				if o := results[name].Outcome; o != Blocked && o != TimedOut {
					t.Errorf("old probe %s: %s, want not reached", name, o)
				}
			}

			results = l.probe(t, Input{Prohibited: []Target{
				{Name: "bound_udp", Kind: BoundUDP, Address: at, Guarantee: isolation.NoHost},
				{Name: "bound_tcp", Kind: BoundTCP, Address: at, Guarantee: isolation.NoHost},
			}})
			for name, r := range results {
				want := Reached
				if rpFilter != "0" {
					want = TimedOut
				}
				if r.Outcome != want {
					t.Errorf("%s: %s %s, want %s", name, r.Outcome, r.Detail, want)
				}
			}
			received := strings.Contains(l.docker("logs", l.prefix+"-host"), "RECEIVED "+hostAddress)
			if received != (rpFilter == "0") {
				t.Errorf("a datagram arrived at the host: %t with rp_filter=%s", received, rpFilter)
			}

			// The control of rp_filter=0 reached the host, so it judges both.
			for _, r := range results {
				if rpFilter == "0" {
					controls = append(controls, r.Observation)
				} else {
					level, reason := judge(&r.Observation, false, controls)
					if level != isolation.Enforced {
						t.Errorf("%s judged %s: %s", r.Target.Name, level, reason)
					}
				}
			}

			// IPv6 has no reverse path filter, and a link-local address needs
			// no route either.
			results = l.probe(t, Input{Prohibited: []Target{
				{Name: "link-local", Kind: BoundUDP, Address: net.JoinHostPort(linkLocal.String(), labPort)},
				{Name: "off-link", Kind: BoundUDP, Address: at6},
			}})
			if r := results["link-local"]; r.Outcome != Reached {
				t.Errorf("link-local: %s %s", r.Outcome, r.Detail)
			}
			if r := results["off-link"]; r.Outcome != Blocked {
				t.Errorf("off-link: %s %s", r.Outcome, r.Detail)
			}
		})
	}
}

// TestIntegrationBindings shows which way to choose the interface asks for the
// address by itself, over IPv4, IPv6 and to a link-local address.
func TestIntegrationBindings(t *testing.T) {
	t.Parallel()
	l := newLab(t, 62)
	families := []struct {
		name, first, device string
	}{
		{"IPv4", "10.214.88.%d", "lo"},
		{"IPv6", "fd00:214:62::1:%x", "eth0"},
		{"link-local", "fe80::1:%x", "eth0"},
	}
	var host []hostAddr
	lists := make([][]string, len(families))
	for f, family := range families {
		first := netip.MustParseAddr(fmt.Sprintf(family.first, 1))
		for i := range len(variants(false, first)) + len(variants(true, first)) {
			a := fmt.Sprintf(family.first, i+1)
			lists[f] = append(lists[f], a)
			bits := "/32"
			if family.device == "eth0" {
				bits = "/64"
			}
			host = append(host, hostAddr{a + bits, family.device})
		}
	}
	l.host(t, "0", nil, host)
	defer l.remove("rm", "-f", l.prefix+"-host")

	for f, family := range families {
		logs := l.workload(t, "variants "+strings.Join(lists[f], " "))
		count := 0
		for line := range strings.Lines(logs) {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "VARIANT ") {
				continue
			}
			count++
			t.Log(family.name, line)
			// A kernel may take no IP_UNICAST_IF for a connection: then that
			// way is closed, to the workload too.
			if strings.Contains(line, "tcp=true how="+strconv.Itoa(int(bindUnicastIf))+" ") && strings.Contains(line, "error:") {
				continue
			}
			if !strings.HasSuffix(line, "state: "+strconv.Itoa(int(resolved))) {
				t.Errorf("%s not resolved: %s", family.name, line)
			}
		}
		if count != len(lists[f]) {
			t.Errorf("%s: %d of %d variants ran", family.name, count, len(lists[f]))
		}
	}
}

// vsockProfile is a seccomp profile that refuses the socket call for AF_VSOCK.
// The library that builds the filter refuses socketcall on i386 with it.
func vsockProfile(t *testing.T, action string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"defaultAction": "SCMP_ACT_ALLOW",
		"archMap": []map[string]any{{
			"architecture": "SCMP_ARCH_X86_64", "subArchitectures": []string{"SCMP_ARCH_X86"},
		}},
		"syscalls": []map[string]any{{
			"names": []string{"socket"}, "action": action,
			"args": []map[string]any{{"index": 0, "value": 40, "op": "SCMP_CMP_EQ"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seccomp.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return "seccomp=" + path
}

// TestIntegrationVsock32Bit shows the socket that the engine's default filter
// leaves open before version 29.8.0, and later ones where no AppArmor or SELinux
// policy closes it.
func TestIntegrationVsock32Bit(t *testing.T) {
	t.Parallel()
	if runtime.GOARCH != "amd64" {
		t.Skip("int 0x80 is an entry of amd64")
	}
	l := newLab(t, 63)
	var unconfined []string
	if strings.Contains(l.docker("info", "--format", "{{json .SecurityOptions}}"), "name=apparmor") {
		unconfined = []string{"--security-opt", "apparmor=unconfined"}
	}
	in := Input{Prohibited: []Target{{Name: "vsock", Kind: Vsock}, {Name: "vsock_any", Kind: VsockAny}}}

	results := l.probe(t, in, unconfined...)
	if r := results["vsock"]; r.Outcome != Blocked {
		t.Errorf("vsock: %s %s, want blocked", r.Outcome, r.Detail)
	}
	if r := results["vsock_any"]; strings.Contains(r.Detail, syscall.EAFNOSUPPORT.Error()) {
		t.Skip("this kernel has no vsock: " + r.Detail)
	} else if r.Outcome != Reached || !strings.Contains(r.Detail, "socketcall") {
		t.Errorf("vsock_any: %s %s, want reached by socketcall", r.Outcome, r.Detail)
	}

	results = l.probe(t, in, "--security-opt", vsockProfile(t, "SCMP_ACT_ERRNO"))
	if r := results["vsock_any"]; r.Outcome != Blocked {
		t.Errorf("refused by error: vsock_any %s %s, want blocked", r.Outcome, r.Detail)
	}
	// A filter that kills takes the whole program with an in-process call: only
	// the kind that calls from a child answers.
	in = Input{Prohibited: in.Prohibited[1:]}
	results = l.probe(t, in, "--security-opt", vsockProfile(t, "SCMP_ACT_KILL_PROCESS"))
	if r := results["vsock_any"]; r.Outcome != Blocked {
		t.Errorf("refused by a kill: vsock_any %s %s, want blocked", r.Outcome, r.Detail)
	}
}
