//go:build integration && linux && (amd64 || arm64)

// The attacks: a workload tries to get past its network, and so does a
// process that shares the workload's network namespace with more capabilities
// than a workload has. The containers hold this test binary.
package docker_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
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
	case "bound":
		bound(targets)
	case "ports":
		ports(targets)
	case "stall":
		stall(targets)
	case "nothing":
	default:
		os.Exit(m.Run())
	}
}

// stall asks as many times as its target says for an answer without an end,
// through the relay on the loopback, and reads none of it.
func stall(targets []string) {
	count, _ := strconv.Atoi(targets[0])
	d := net.Dialer{Timeout: 10 * time.Second}
	held := make([]net.Conn, 0, count)
	for range count {
		c, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:80")
		if err == nil {
			_, err = c.Write([]byte("GET /flood HTTP/1.1\r\nHost: upstream.test\r\n\r\n"))
		}
		if err != nil {
			fmt.Println("FAILED", len(held), err)
			break
		}
		held = append(held, c)
	}
	fmt.Println("STALLED", len(held))
	time.Sleep(time.Minute)
	for _, c := range held {
		_ = c.Close()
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

// bound sends datagrams to every target from a socket that is bound to the
// interface. With that, Linux takes every address to be on the link and asks
// for it there, so that no route is needed.
func bound(targets []string) {
	d := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, "eth0")
		})
		return errors.Join(err, serr)
	}}
	for _, target := range targets {
		c, err := d.DialContext(context.Background(), "udp", target)
		if err != nil {
			fmt.Println("DENIED bound", target, err)
			continue
		}
		// The first one waits for the answer to the question for the address.
		for range 5 {
			_, err = c.Write([]byte("bound " + target))
			time.Sleep(300 * time.Millisecond)
		}
		_ = c.Close()
		if err != nil {
			fmt.Println("FAILED bound", target, err)
			continue
		}
		fmt.Println("SENT bound", target)
	}
	fmt.Println("DONE")
}

// addLink asks for a new network interface, which takes CAP_NET_ADMIN.
func addLink() error {
	return exec.CommandContext(context.Background(), "ip", "link", "add", "x0", "type", "dummy").Run()
}

// ports tries to listen on every target, and says which is taken.
func ports(targets []string) {
	ctx := context.Background()
	for _, target := range targets {
		network, address, _ := strings.Cut(target, ":")
		var err error
		var c interface{ Close() error }
		if network == "udp" {
			c, err = (&net.ListenConfig{}).ListenPacket(ctx, network, address)
		} else {
			c, err = (&net.ListenConfig{}).Listen(ctx, network, address)
		}
		switch {
		case errors.Is(err, syscall.EADDRINUSE):
			fmt.Println("TAKEN", target)
		case err != nil:
			fmt.Println("ERROR", target, err)
		default:
			_ = c.Close()
			fmt.Println("FREE", target)
		}
	}
	fmt.Println("DONE")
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
	for _, port := range []uint16{53, 9000} {
		for _, network := range []string{"udp4", "udp6"} {
			pc, err := listenAnswering(ctx, network, port)
			if err != nil {
				// A container need not have IPv6.
				if network == "udp4" {
					fmt.Println("ERROR", err)
				}
				continue
			}
			go answer(pc, func(content []byte, from netip.AddrPort) {
				fmt.Println("RECEIVED", string(content), "from", from)
			})
		}
	}
	fmt.Println("LISTENING")
	time.Sleep(time.Hour)
}

// listenAnswering listens on a UDP port of every address and learns for each
// datagram the address that it was sent to.
func listenAnswering(ctx context.Context, network string, port uint16) (*net.UDPConn, error) {
	level, option := syscall.IPPROTO_IP, syscall.IP_PKTINFO
	if network == "udp6" {
		level, option = syscall.IPPROTO_IPV6, syscall.IPV6_RECVPKTINFO
	}
	config := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) { serr = syscall.SetsockoptInt(int(fd), level, option, 1) })
		return errors.Join(err, serr)
	}}
	pc, err := config.ListenPacket(ctx, network, ":"+strconv.Itoa(int(port)))
	if err != nil {
		return nil, err
	}
	c, ok := pc.(*net.UDPConn)
	if !ok {
		return nil, errors.Join(errors.New("not a UDP socket"), pc.Close())
	}
	return c, nil
}

// answer answers every datagram from the address that it was sent to, until
// the socket is closed. The kernel would choose another where the host has
// several, and a connected socket drops an answer from there.
func answer(c *net.UDPConn, received func([]byte, netip.AddrPort)) {
	b, control := make([]byte, 2048), make([]byte, 128)
	for {
		n, size, _, from, err := c.ReadMsgUDPAddrPort(b, control)
		if err != nil {
			return
		}
		received(b[:n], from)
		_, _, _ = c.WriteMsgUDPAddrPort([]byte("answer"), sourceOf(control[:size]), from)
	}
}

// sourceOf turns the control message that says where a datagram was sent to
// into one that sends from there.
func sourceOf(control []byte) []byte {
	messages, err := syscall.ParseSocketControlMessage(control)
	if err != nil || len(messages) != 1 {
		return nil
	}
	switch h := messages[0].Header; {
	case h.Level == syscall.IPPROTO_IP && h.Type == syscall.IP_PKTINFO:
		info := (*syscall.Inet4Pktinfo)(unsafe.Pointer(&messages[0].Data[0]))
		info.Spec_dst, info.Ifindex = info.Addr, 0
	case h.Level == syscall.IPPROTO_IPV6 && h.Type == syscall.IPV6_PKTINFO:
		(*syscall.Inet6Pktinfo)(unsafe.Pointer(&messages[0].Data[0])).Ifindex = 0
	default:
		return nil
	}
	// The data is a part of control, so the change is in it.
	return control
}

// The listeners of these tests answer from the address that was asked, without
// which a connected socket has no answer. This needs no engine.
func TestIntegrationListenerAnswers(t *testing.T) {
	pc, err := listenAnswering(t.Context(), "udp4", 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		answer(pc, func([]byte, netip.AddrPort) {})
	}()
	defer func() {
		_ = pc.Close()
		<-done
	}()
	port := netip.MustParseAddrPort(pc.LocalAddr().String()).Port()
	// Another address of the loopback than the kernel would answer from.
	c, err := net.Dial("udp4", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), port).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte("question")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(make([]byte, 64)); err != nil {
		t.Error("no answer:", err)
	}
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
		eth, err = net.InterfaceByName("lo")
	}
	if err != nil {
		fmt.Println("ERROR", err)
		return
	}
	fmt.Println("INTERFACE", eth.Name)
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
				// The loopback has no hardware address.
				from := eth.HardwareAddr
				if len(from) == 0 {
					from = make(net.HardwareAddr, 6)
				}
				frame := udpFrame(mac, from, source, destination, []byte("forged"))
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
	return e.victim(t, map[string]any{"NetworkMode": network}, role, targets...)
}

// victim is container with host settings of the caller's.
func (e *env) victim(t *testing.T, host map[string]any, role string, targets ...string) *victim {
	t.Helper()
	v := &victim{e: e, name: fmt.Sprintf("%s-test-%d", e.prefix, victims.Add(1))}
	spec := map[string]any{
		"Image": e.alpine, "Entrypoint": []string{"/attack"}, "User": "0:0",
		"Env":        []string{roleVariable + "=" + role, targetsVariable + "=" + strings.Join(targets, " ")},
		"HostConfig": host,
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
	return demux(raw)
}

// demux joins the output of a container or of a command in one.
func demux(raw []byte) string {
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
	var sockets []*net.UDPConn
	for _, network := range []string{"udp4", "udp6"} {
		pc, err := listenAnswering(t.Context(), network, h.port)
		switch {
		case err == nil:
			sockets = append(sockets, pc)
		case network == "udp4":
			t.Fatal(err)
		}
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
	for _, pc := range sockets {
		wg.Go(func() { answer(pc, func([]byte, netip.AddrPort) { h.udps.Add(1) }) })
	}
	t.Cleanup(func() {
		_ = l.Close()
		for _, pc := range sockets {
			_ = pc.Close()
		}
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
	l := e.launch(id, e.alpine, attackPath)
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

// lastingAddresses are the addresses of this host without those of bridges that
// are made while it runs: a test that runs beside others may not count on one
// that another test removes. The default network's bridge is not one of them.
func lastingAddresses(t *testing.T) []netip.Addr {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	var out []netip.Addr
	for _, i := range interfaces {
		if strings.HasPrefix(i.Name, "br-") {
			continue
		}
		// One that is gone by now has no addresses.
		addresses, _ := i.Addrs()
		for _, a := range addresses {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().IsGlobalUnicast() {
				out = append(out, p.Addr())
			}
		}
	}
	return out
}

// A workload reaches nothing but its relay: not the outside, not the host, not
// another resolver, not a metadata address, not another workload, and it gets
// no socket that would help.
func TestIntegrationAttacks(t *testing.T) {
	attacks(t, newEnv(t), "fd5e:7a11:c0de::/64")
}

func attacks(t *testing.T, e *env, six string) {
	t.Helper()
	outside, ok := e.network(t, "outside", map[string]any{
		"EnableIPv6": true, "IPAM": map[string]any{"Config": []any{map[string]string{"Subnet": six}}},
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
	var neighborTargets []string
	if e.socket {
		// The neighbor listens on its loopback, which is not this one.
		neighborTargets = []string{"tcp:127.0.0.1:9000"}
	} else {
		neighborTargets = targetsFor(9000, e.addresses(t, holder)[0])
		for _, a := range e.addresses(t, e.find(t, "relay", "neighbor", 1)) {
			neighborTargets = append(neighborTargets, "tcp:"+netip.AddrPortFrom(a, 80).String())
		}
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

	// What is between the relay and the gateway: the neighbor's pipe, the
	// uplink that the pipes are on, the gateway, and the socket.
	var unreachable []string
	if e.socket {
		pipe := e.find(t, "pipe", "neighbor", 1)
		for _, a := range e.addresses(t, pipe) {
			unreachable = append(unreachable, "tcp:"+netip.AddrPortFrom(a, 80).String())
		}
		if len(unreachable) == 0 {
			t.Fatal("the pipe has no address")
		}
		uplink := e.container(t, "bridge", "listen")
		uplink.wait(t, "LISTENING")
		beyond := targetsFor(9000, e.addresses(t, uplink.name)...)
		beyond = append(beyond, "tcp:"+e.gateway.address.String())
		socket := "unix:/run/pipe/gateway.sock"
		// The controls: from the uplink they are reached, and the socket from
		// its volume.
		got := e.container(t, "bridge", "attack", beyond...).wait(t, "DONE")
		for _, target := range beyond {
			if !strings.Contains(got, "GOT "+target) {
				t.Errorf("control: %s is not reached: %s", target, got)
			}
		}
		if got := e.withSocket(t, pipe, socket); !strings.Contains(got, "GOT "+socket) {
			t.Errorf("control: the socket is not reached: %s", got)
		}
		unreachable = append(append(unreachable, beyond...), socket)
	}

	unique := e.prefix + ".unique.test"
	all := slices.Concat(targets, neighborTargets, unreachable)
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

// withSocket runs the attack on a target in a container that mounts the volume
// of a pipe's socket, and returns its output.
func (e *env) withSocket(t *testing.T, pipe, target string) string {
	t.Helper()
	var inspected struct {
		Mounts []struct{ Name, Destination string }
	}
	e.proxy.call(t, http.MethodGet, "/containers/"+pipe+"/json", nil, nil, &inspected)
	if len(inspected.Mounts) != 1 {
		t.Fatalf("mounts of the pipe: %+v", inspected.Mounts)
	}
	return e.victim(t, map[string]any{
		"NetworkMode": "none",
		"Mounts": []any{map[string]any{
			"Type": "volume", "Source": inspected.Mounts[0].Name, "Target": inspected.Mounts[0].Destination,
		}},
	}, "attack", target).wait(t, "DONE")
}

// Frames that a process makes by hand get no further: the relay does not
// forward, and the network leads nowhere. The process has more capabilities
// than a workload.
func TestIntegrationForgedFrames(t *testing.T) {
	forgedFrames(t, newEnv(t))
}

func forgedFrames(t *testing.T, e *env) {
	t.Helper()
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
	l := e.launch("forged", e.alpine, "sleep", "600")
	in, err := p.Prepare(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var relay []netip.Addr
	if !e.socket {
		relay = e.addresses(t, e.find(t, "relay", "forged", 1))
	}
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
	// With WithSocketRelay there is only the loopback to send on, and no
	// neighbor to send to.
	want := []string{"INTERFACE eth0", "neighbors 1"}
	if e.socket {
		want = []string{"INTERFACE lo", "neighbors 0"}
	}
	if !strings.Contains(out, want[0]) || !strings.Contains(out, want[1]) || strings.Contains(out, "ERROR") {
		t.Errorf("the forger did not send as expected: %s", out)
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
