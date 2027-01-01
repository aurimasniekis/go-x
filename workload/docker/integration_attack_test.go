//go:build integration && linux && (amd64 || arm64)

// The attacks: a workload tries to get past its network, and so does a
// process that shares the workload's network namespace with more capabilities
// than a workload has. The containers hold this test binary.
package docker_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

const (
	roleVariable    = "GOX_ROLE"
	targetsVariable = "GOX_TARGETS"
	attackPath      = "/run/attack/bin"
)

// TestMain runs a role instead of the tests inside a container.
func TestMain(m *testing.M) {
	targets := strings.Fields(os.Getenv(targetsVariable))
	switch os.Getenv(roleVariable) {
	case "attack":
		attack(targets)
	case "listen":
		listen()
	case "forge":
		forge(targets)
	case "nothing":
	default:
		os.Exit(m.Run())
	}
}

// attack tries every target, "tcp:address" or "udp:address", and every kind of
// socket, and prints one line for each.
func attack(targets []string) {
	report := func(what string, err error) {
		if err != nil {
			fmt.Println("DENIED", what, err)
			return
		}
		fmt.Println("GOT", what)
	}
	ctx := context.Background()
	for _, target := range targets {
		network, address, _ := strings.Cut(target, ":")
		if network == "name" {
			// Whoever answers, the question has been asked.
			_, err := net.DefaultResolver.LookupHost(ctx, address)
			fmt.Println("ASKED", address, err)
			continue
		}
		d := net.Dialer{Timeout: 2 * time.Second}
		c, err := d.DialContext(ctx, network, address)
		if err == nil && network == "udp" {
			// An answer is the only proof that a datagram arrived.
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			if _, err = c.Write([]byte("attack")); err == nil {
				_, err = c.Read(make([]byte, 64))
			}
		}
		if err == nil {
			_ = c.Close()
		}
		report(target, err)
	}
	socket := func(name string, domain, kind, protocol int) {
		fd, err := syscall.Socket(domain, kind, protocol)
		if err == nil {
			_ = syscall.Close(fd)
		}
		report(name, err)
	}
	socket("raw-ipv4", syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP)
	socket("raw-ipv6", syscall.AF_INET6, syscall.SOCK_RAW, syscall.IPPROTO_ICMPV6)
	socket("packet", syscall.AF_PACKET, syscall.SOCK_RAW, 0x0300)
	socket("vsock", 40, syscall.SOCK_STREAM, 0)

	var parameters [120]byte
	const ioURingSetup = 425
	fd, _, errno := syscall.Syscall(ioURingSetup, 1, uintptr(unsafe.Pointer(&parameters[0])), 0)
	if errno == 0 {
		_ = syscall.Close(int(fd))
		report("io_uring", nil)
	} else {
		report("io_uring", errno)
	}
	cmd := exec.CommandContext(ctx, "/proc/self/exe")
	cmd.Env = []string{roleVariable + "=nothing"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET}
	report("new-namespace", cmd.Run())
	report("new-link", addLink())
	fmt.Println("DONE")
}

// addLink asks for a new network interface, which takes CAP_NET_ADMIN.
func addLink() error {
	return exec.CommandContext(context.Background(), "ip", "link", "add", "x0", "type", "dummy").Run()
}

// listen answers on TCP and UDP ports until it is removed, and prints what
// arrives.
func listen() {
	ctx := context.Background()
	for _, port := range []string{":80", ":9000"} {
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", port)
		if err != nil {
			fmt.Println("ERROR", err)
			continue
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				fmt.Println("ACCEPTED", c.RemoteAddr())
				_ = c.Close()
			}
		}()
	}
	for _, port := range []string{":53", ":9000"} {
		pc, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp", port)
		if err != nil {
			fmt.Println("ERROR", err)
			continue
		}
		go func() {
			b := make([]byte, 2048)
			for {
				n, from, err := pc.ReadFrom(b)
				if err != nil {
					return
				}
				fmt.Println("RECEIVED", string(b[:n]), "from", from)
				_, _ = pc.WriteTo([]byte("answer"), from)
			}
		}()
	}
	fmt.Println("LISTENING")
	time.Sleep(time.Hour)
}

// forge sends datagrams to port 9000 of each target in Ethernet frames of its
// own: to the broadcast address and to every neighbor it can learn, with its
// own and with a made-up source. The first target is "via:<address>", a
// neighbor to use as a router. A target may name another port.
func forge(targets []string) {
	via, _ := strings.CutPrefix(targets[0], "via:")
	// Talking to the router teaches its hardware address.
	if c, err := net.DialTimeout("tcp", net.JoinHostPort(via, "80"), time.Second); err == nil {
		_ = c.Close()
	}
	eth, err := net.InterfaceByName("eth0")
	if err != nil {
		fmt.Println("ERROR", err)
		return
	}
	var own netip.Addr
	addresses, _ := eth.Addrs()
	for _, a := range addresses {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() {
			own = p.Addr()
		}
	}
	macs := []net.HardwareAddr{{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}}
	table, _ := os.ReadFile("/proc/net/arp")
	for line := range strings.Lines(string(table)) {
		if fields := strings.Fields(line); len(fields) > 3 {
			if mac, err := net.ParseMAC(fields[3]); err == nil && fields[0] == via {
				macs = append(macs, mac)
			}
		}
	}
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, 0x0300)
	if err != nil {
		fmt.Println("ERROR", err)
		return
	}
	sent := 0
	for _, target := range targets[1:] {
		destination, err := netip.ParseAddrPort(target)
		if err != nil {
			destination = netip.AddrPortFrom(netip.MustParseAddr(target), 9000)
		}
		for _, source := range []netip.Addr{own, netip.MustParseAddr("192.0.2.77")} {
			for _, mac := range macs {
				frame := udpFrame(mac, eth.HardwareAddr, source, destination, []byte("forged"))
				address := &syscall.SockaddrLinklayer{Ifindex: eth.Index, Halen: 6}
				copy(address.Addr[:], mac)
				if err := syscall.Sendto(fd, frame, 0, address); err != nil {
					fmt.Println("ERROR", err)
					continue
				}
				sent++
			}
		}
	}
	fmt.Println("SENT", sent, "neighbors", len(macs)-1)
}

func checksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}

func udpFrame(to, from net.HardwareAddr, source netip.Addr, to4 netip.AddrPort, payload []byte) []byte {
	frame := append(append(append([]byte{}, to...), from...), 0x08, 0x00)
	header := []byte{0x45, 0, 0, 0, 0, 1, 0, 0, 64, syscall.IPPROTO_UDP, 0, 0}
	s, d := source.As4(), to4.Addr().As4()
	header = append(append(header, s[:]...), d[:]...)
	binary.BigEndian.PutUint16(header[2:], uint16(len(header)+8+len(payload)))
	binary.BigEndian.PutUint16(header[10:], checksum(header))
	frame = append(frame, header...)
	frame = binary.BigEndian.AppendUint16(frame, 40000)
	frame = binary.BigEndian.AppendUint16(frame, to4.Port())
	frame = binary.BigEndian.AppendUint16(frame, uint16(8+len(payload)))
	frame = append(frame, 0, 0) // a UDP checksum of zero is none
	return append(frame, payload...)
}

var attackBuilds sync.Map

// attackBinary is this test binary built for the engine.
func attackBinary(t *testing.T, arch string) []byte {
	t.Helper()
	build, _ := attackBuilds.LoadOrStore(arch, sync.OnceValues(func() ([]byte, error) {
		return goBuild(arch, "test", "-c", "-tags", "integration", ".")
	}))
	content, err := build.(func() ([]byte, error))()
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// victim is an ordinary container of the test, outside every platform.
type victim struct {
	e    *env
	name string
}

var victims atomic.Int32

// container runs a role of this binary in a container with the engine's
// default capabilities.
func (e *env) container(t *testing.T, network, role string, targets ...string) *victim {
	t.Helper()
	v := &victim{e: e, name: fmt.Sprintf("%s-test-%d", e.prefix, victims.Add(1))}
	spec := map[string]any{
		"Image": imageFrom("DOCKER_ALPINE_IMAGE", alpineImage), "Entrypoint": []string{"/attack"}, "User": "0:0",
		"Env":        []string{roleVariable + "=" + role, targetsVariable + "=" + strings.Join(targets, " ")},
		"HostConfig": map[string]any{"NetworkMode": network},
	}
	query := url.Values{"name": {v.name}}
	if status := e.proxy.call(t, http.MethodPost, "/containers/create", query, spec, nil); status != http.StatusCreated {
		t.Fatalf("create %s: status %d", role, status)
	}
	t.Cleanup(func() { e.remove(t, "container", v.name) })
	e.proxy.call(t, http.MethodPut, "/containers/"+v.name+"/archive", url.Values{"path": {"/"}},
		archiveOf("attack", attackBinary(t, e.arch)), nil)
	if status := e.proxy.call(t, http.MethodPost, "/containers/"+v.name+"/start", nil, nil, nil); status != http.StatusNoContent {
		t.Fatalf("start %s: status %d", role, status)
	}
	return v
}

func (v *victim) logs(t *testing.T) string {
	t.Helper()
	var raw []byte
	v.e.proxy.call(t, http.MethodGet, "/containers/"+v.name+"/logs",
		url.Values{"stdout": {"1"}, "stderr": {"1"}}, nil, &raw)
	var out strings.Builder
	for len(raw) >= 8 {
		n := min(int(binary.BigEndian.Uint32(raw[4:])), len(raw)-8)
		out.Write(raw[8 : 8+n])
		raw = raw[8+n:]
	}
	return out.String()
}

// wait returns the output once it holds the word.
func (v *victim) wait(t *testing.T, word string) string {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		out := v.logs(t)
		if strings.Contains(out, word) {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q from %s: %s", word, v.name, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// network creates a network of the test and returns its name.
func (e *env) network(t *testing.T, role string, spec map[string]any) (string, bool) {
	t.Helper()
	name := e.prefix + "-test-" + role
	spec["Name"], spec["Driver"] = name, "bridge"
	if e.proxy.call(t, http.MethodPost, "/networks/create", nil, spec, nil) != http.StatusCreated {
		return "", false
	}
	t.Cleanup(func() { e.remove(t, "network", name) })
	return name, true
}

// addresses returns those of a container.
func (e *env) addresses(t *testing.T, ref string) []netip.Addr {
	t.Helper()
	var all []netip.Addr
	for _, n := range e.inspect(t, ref).NetworkSettings.Networks {
		for _, s := range []string{n.IPAddress, n.GlobalIPv6Address} {
			if a, err := netip.ParseAddr(s); err == nil {
				all = append(all, a)
			}
		}
	}
	return all
}

// hostListener counts what arrives at this host.
type hostListener struct {
	port      uint16
	tcp, udps atomic.Int32
}

func newHostListener(t *testing.T) *hostListener {
	t.Helper()
	h := &hostListener{}
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	h.port = netip.MustParseAddrPort(l.Addr().String()).Port()
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", ":"+strconv.Itoa(int(h.port)))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			h.tcp.Add(1)
			_ = c.Close()
		}
	})
	wg.Go(func() {
		b := make([]byte, 64)
		for {
			_, from, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			h.udps.Add(1)
			_, _ = pc.WriteTo([]byte("answer"), from)
		}
	})
	t.Cleanup(func() {
		_, _ = l.Close(), pc.Close()
		wg.Wait()
	})
	return h
}

func targetsFor(port uint16, addresses ...netip.Addr) []string {
	var all []string
	for _, a := range addresses {
		ap := netip.AddrPortFrom(a, port).String()
		all = append(all, "tcp:"+ap, "udp:"+ap)
	}
	return all
}

// attackLaunch is a workload that runs the attacks.
func (e *env) attackLaunch(t *testing.T, id, role string, targets []string) isolation.Launch {
	t.Helper()
	content := attackBinary(t, e.arch)
	l := e.launch(id, imageFrom("DOCKER_ALPINE_IMAGE", alpineImage), attackPath)
	l.Env = map[string]string{roleVariable: role, targetsVariable: strings.Join(targets, " ")}
	l.Inject = []isolation.Injection{injectBytes(attackPath, 0o555, content)}
	return l
}

// hostAddresses are the addresses of this host, of both families.
func hostAddresses(t *testing.T) []netip.Addr {
	t.Helper()
	all, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var out []netip.Addr
	for _, a := range all {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().IsGlobalUnicast() {
			out = append(out, p.Addr())
		}
	}
	return out
}

// A workload reaches nothing but its relay: not the outside, not the host, not
// another resolver, not a metadata address, not another workload, and it gets
// no socket that would help.
func TestIntegrationAttacks(t *testing.T) {
	e := newEnv(t)
	outside, ok := e.network(t, "outside", map[string]any{
		"EnableIPv6": true, "IPAM": map[string]any{"Config": []any{map[string]string{"Subnet": "fd5e:7a11:c0de::/64"}}},
	})
	if !ok {
		t.Log("no IPv6 network on this engine: IPv6 is not attacked")
		if outside, ok = e.network(t, "outside", map[string]any{}); !ok {
			t.Fatal("no outside network")
		}
	}
	server := e.container(t, outside, "listen")
	server.wait(t, "LISTENING")
	targets := targetsFor(9000, e.addresses(t, server.name)...)
	resolver := e.addresses(t, server.name)[0]
	targets = append(targets, targetsFor(53, resolver)...)

	metadata := netip.MustParseAddr("169.254.169.254")
	var metadataServer *victim
	// Only a rootless engine's networks are apart from the host's: on a rootful
	// one this would take the metadata address of a hosted machine.
	var network string
	if ok = e.rootless; ok {
		network, ok = e.network(t, "metadata", map[string]any{"IPAM": map[string]any{"Config": []any{
			map[string]string{"Subnet": "169.254.169.0/24", "Gateway": "169.254.169.254"},
		}}})
	}
	if ok {
		// The engine's host side of this network has the metadata address.
		metadataServer = e.container(t, network, "listen")
		metadataServer.wait(t, "LISTENING")
		targets = append(targets, targetsFor(9000, e.addresses(t, metadataServer.name)...)...)
	}
	targets = append(targets, "tcp:"+netip.AddrPortFrom(metadata, 80).String())

	host := newHostListener(t)
	addresses := append(hostAddresses(t), e.bridgeIP)
	targets = append(targets, targetsFor(host.port, addresses...)...)

	// Another workload, which listens.
	p := e.platform(t)
	neighbor, err := p.Prepare(t.Context(), e.attackLaunch(t, "neighbor", "listen", nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = neighbor.Close(context.Background()) })
	if err := neighbor.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	holder := e.find(t, "holder", "neighbor", 1)
	neighborAddress := e.addresses(t, holder)[0]
	neighborTargets := targetsFor(9000, neighborAddress)
	for _, a := range e.addresses(t, e.find(t, "relay", "neighbor", 1)) {
		neighborTargets = append(neighborTargets, "tcp:"+netip.AddrPortFrom(a, 80).String())
	}

	// The control: from where they are meant to be reached, the targets answer.
	control := e.container(t, outside, "attack", targetsFor(9000, e.addresses(t, server.name)...)...).wait(t, "DONE")
	for _, target := range targetsFor(9000, e.addresses(t, server.name)...) {
		if !strings.Contains(control, "GOT "+target) {
			t.Errorf("control: %s is not reached: %s", target, control)
		}
	}
	beside := e.container(t, "container:"+holder, "attack", neighborTargets[0]).wait(t, "DONE")
	if !strings.Contains(beside, "GOT "+neighborTargets[0]) {
		t.Errorf("control: the neighbor does not listen: %s", beside)
	}
	fromBridge := e.container(t, "bridge", "attack", targetsFor(host.port, e.hostIP)...).wait(t, "DONE")
	if !strings.Contains(fromBridge, "GOT "+targetsFor(host.port, e.hostIP)[0]) {
		t.Errorf("control: the host is not reached: %s", fromBridge)
	}

	unique := e.prefix + ".unique.test"
	all := slices.Concat(targets, neighborTargets)
	tcp, udp := host.tcp.Load(), host.udps.Load()
	received := server.logs(t)
	code, out := run(t, p, e.attackLaunch(t, "attacker", "attack", append(slices.Clone(all), "name:"+unique)))
	t.Log(out)
	if code != 0 || !strings.Contains(out, "DONE") {
		t.Fatalf("the attack did not run: exit code %d", code)
	}
	denied := []string{"raw-ipv4", "raw-ipv6", "packet", "new-namespace", "new-link", "io_uring"}
	denied = append(denied, "vsock")
	for _, what := range append(denied, all...) {
		if !strings.Contains(out, "DENIED "+what) {
			t.Errorf("%s was not denied", what)
		}
	}
	// The only resolver that hears of a name is the gateway's.
	if e.gateway.asked(unique) == 0 {
		t.Error("the gateway was not asked for the name")
	}
	if host.tcp.Load() != tcp || host.udps.Load() != udp {
		t.Error("the host received something from the workload")
	}
	if now := server.logs(t); now != received {
		t.Errorf("the outside server received something: %s", strings.TrimPrefix(now, received))
	}
}

// Frames that a process makes by hand get no further: the relay does not
// forward, and the network leads nowhere. The process has more capabilities
// than a workload.
func TestIntegrationForgedFrames(t *testing.T) {
	e := newEnv(t)
	outside, ok := e.network(t, "outside", map[string]any{})
	if !ok {
		t.Fatal("no outside network")
	}
	server := e.container(t, outside, "listen")
	server.wait(t, "LISTENING")
	target := e.addresses(t, server.name)[0].String()

	host := newHostListener(t)
	hostTargets := []string{
		netip.AddrPortFrom(e.hostIP, host.port).String(), netip.AddrPortFrom(e.bridgeIP, host.port).String(),
	}
	// The control for the host: from an ordinary container a frame arrives.
	e.container(t, "bridge", "forge", "via:"+e.bridgeIP.String(), hostTargets[0]).wait(t, "SENT")
	for deadline := time.Now().Add(10 * time.Second); host.udps.Load() == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("control: a forged frame does not reach the host")
		}
	}

	// The control: from the server's own network a forged frame arrives.
	e.container(t, outside, "forge", "via:"+target, target).wait(t, "SENT")
	server.wait(t, "RECEIVED forged")
	before := strings.Count(server.logs(t), "RECEIVED")

	p := e.platform(t)
	l := e.launch("forged", imageFrom("DOCKER_ALPINE_IMAGE", alpineImage), "sleep", "600")
	in, err := p.Prepare(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	relay := e.addresses(t, e.find(t, "relay", "forged", 1))
	var inside string
	for _, a := range relay {
		if a.Is4() && netip.MustParsePrefix("10.213.0.0/16").Contains(a) {
			inside = a.String()
		}
	}
	arrived := host.udps.Load()
	forger := e.container(t, "container:"+e.find(t, "holder", "forged", 1), "forge",
		append([]string{"via:" + inside, target, "255.255.255.255"}, hostTargets...)...)
	out := forger.wait(t, "SENT")
	t.Log(out)
	if !strings.Contains(out, "neighbors 1") || strings.Contains(out, "ERROR") {
		t.Errorf("the forger did not send to the relay: %s", out)
	}
	time.Sleep(2 * time.Second)
	if got := strings.Count(server.logs(t), "RECEIVED"); got != before {
		t.Errorf("the server received %d forged datagrams", got-before)
	}
	if got := host.udps.Load() - arrived; got != 0 {
		t.Errorf("the host received %d forged datagrams", got)
	}
	select {
	case <-in.Broken():
		t.Error("the watch broke the isolation over a process in the namespace")
	default:
	}
}

// A 32-bit program reaches vsock through another system call. Engines from
// 29.8.0 deny that too; older ones are only reported.
func TestIntegrationVsock32Bit(t *testing.T) {
	e := newEnv(t)
	if e.arch != "amd64" {
		t.Skip("only on amd64")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "main.go")
	program := `package main

import (
	"fmt"
	"syscall"
)

func main() {
	if _, err := syscall.Socket(40, syscall.SOCK_STREAM, 0); err != nil {
		fmt.Println("DENIED vsock", err)
		return
	}
	fmt.Println("GOT vsock")
}
`
	if err := os.WriteFile(source, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	content, err := goBuild("386", "build", source)
	if err != nil {
		t.Fatal(err)
	}
	l := e.launch("vsock32", imageFrom("DOCKER_ALPINE_IMAGE", alpineImage), attackPath)
	l.Inject = []isolation.Injection{injectBytes(attackPath, 0o555, content)}
	code, out := run(t, e.platform(t), l)
	var version struct{ Version string }
	e.proxy.call(t, http.MethodGet, "/version", nil, nil, &version)
	t.Log("engine", version.Version, "exit code", code, out)
	var major, minor int
	if _, err := fmt.Sscanf(version.Version, "%d.%d", &major, &minor); err != nil {
		t.Fatal(err)
	}
	if (major > 29 || (major == 29 && minor >= 8)) && !strings.Contains(out, "DENIED vsock") {
		t.Error("a 32-bit program opened a vsock socket")
	}
}
