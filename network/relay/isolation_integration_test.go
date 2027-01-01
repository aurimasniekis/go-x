//go:build integration && linux && (amd64 || arm64)

// The probes of this file run a relay on two Docker networks, one of a
// workload without a route anywhere and one leading outside, and try to get
// past it: with a forged source from the workload, and with a connection from
// outside. Each probe first runs against unprotected sockets, where it has to
// succeed, so that a broken probe cannot pass for a working relay. Last, the
// relay's interface is recreated.
//
// They are opt-in: go test -tags integration -run TestIntegration ./...
// They need Docker and no image: the containers hold this test binary.
package relay_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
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
	"unsafe"

	"github.com/aurimasniekis/go-x/network/relay"
)

const roleVariable = "RELAY_PROBE"

// TestIntegrationProbe is what runs inside the containers.
func TestIntegrationProbe(t *testing.T) {
	t.Parallel()
	args := strings.Fields(os.Getenv(roleVariable))
	if len(args) == 0 {
		t.Skip("not in a probe container")
	}
	switch role := args[0]; role {
	case "relay": // relay <listen> <source prefix or none>
		c := relay.ClientConfig{
			Listen: netip.MustParseAddr(args[1]), Ports: []uint16{80}, DNS: true,
			Gateway:          "192.0.2.1:8443", // nothing answers there
			TLS:              &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: x509.NewCertPool()},
			Token:            func(context.Context) (string, error) { return "t", nil },
			HandshakeTimeout: time.Second,
		}
		if args[2] != "none" {
			c.Sources = []netip.Prefix{netip.MustParsePrefix(args[2])}
		}
		t.Log(relay.Run(t.Context(), c))
	case "open": // open <listen>: the same ports on sockets of no protection
		openSockets(t, args[1])
	case "receive": // receive <address>: waits for one datagram
		pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", args[1])
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("READY")
		_ = pc.SetReadDeadline(time.Now().Add(8 * time.Second))
		if n, from, err := pc.ReadFrom(make([]byte, 2048)); err != nil {
			fmt.Println("RECEIVED nothing:", err)
		} else {
			fmt.Println("RECEIVED", n, "bytes from", from)
		}
	case "forge": // forge <source:port> <destination>: one DNS query
		forge(t, netip.MustParseAddrPort(args[1]), netip.MustParseAddr(args[2]))
	case "query": // query <server>: an ordinary DNS query
		c, err := (&net.Dialer{}).DialContext(t.Context(), "udp", net.JoinHostPort(args[1], "53"))
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(8 * time.Second))
		_, _ = c.Write(dnsQuery(1, 0))
		if n, err := c.Read(make([]byte, 2048)); err != nil {
			fmt.Println("ANSWER none:", err)
		} else {
			fmt.Println("ANSWER", n)
		}
	case "connect": // connect <address> [<via>]: optionally adding a route
		if len(args) > 2 {
			addRoute(t, netip.MustParseAddr(strings.Split(args[1], ":")[0]), netip.MustParseAddr(args[2]))
		}
		if c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(t.Context(), "tcp", args[1]); err != nil {
			fmt.Println("CONNECT failed:", err)
		} else {
			fmt.Println("CONNECT succeeded from", c.LocalAddr())
		}
	default:
		t.Fatal("unknown role", role)
	}
}

func openSockets(t *testing.T, address string) {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(address, "80"))
	if err != nil {
		t.Fatal(err)
	}
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", net.JoinHostPort(address, "53"))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	buf := make([]byte, 2048)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		_, _ = pc.WriteTo(buf[:n], from)
	}
}

// forge sends a DNS query with a source that is not the sender's. It needs
// CAP_NET_RAW, which Docker gives by default.
func forge(t *testing.T, source netip.AddrPort, to netip.Addr) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_RAW)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	query := dnsQuery(1, 0)
	src, dst := source.Addr().As4(), to.As4()
	p := make([]byte, 28)
	p[0], p[8], p[9] = 0x45, 64, syscall.IPPROTO_UDP
	copy(p[12:], src[:])
	copy(p[16:], dst[:])
	binary.BigEndian.PutUint16(p[20:], source.Port())
	binary.BigEndian.PutUint16(p[22:], 53)
	binary.BigEndian.PutUint16(p[24:], uint16(8+len(query))) // no checksum
	p = append(p, query...)
	binary.BigEndian.PutUint16(p[2:], uint16(len(p)))
	if err := syscall.Sendto(fd, p, 0, &syscall.SockaddrInet4{Addr: dst}); err != nil {
		t.Fatal(err)
	}
	fmt.Println("FORGED")
}

// addRoute sends packets for one host through via. It needs CAP_NET_ADMIN.
func addRoute(t *testing.T, host, via netip.Addr) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	// struct rtentry of 64-bit Linux.
	var r struct {
		_             uint64
		dst, gw, mask syscall.RawSockaddrInet4
		flags         uint16
		_             [6]byte
		_             [6]uint64
	}
	r.dst = syscall.RawSockaddrInet4{Family: syscall.AF_INET, Addr: host.As4()}
	r.gw = syscall.RawSockaddrInet4{Family: syscall.AF_INET, Addr: via.As4()}
	r.mask = syscall.RawSockaddrInet4{Family: syscall.AF_INET, Addr: [4]byte{255, 255, 255, 255}}
	r.flags = syscall.RTF_UP | syscall.RTF_GATEWAY | syscall.RTF_HOST
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCADDRT,
		uintptr(unsafe.Pointer(&r))); errno != 0 { //nolint:gosec // G103: the ioctl takes a pointer
		t.Fatal("add route:", errno)
	}
}

// lab is the two networks and the containers on them.
type lab struct {
	t      *testing.T
	prefix string
	image  string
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

const (
	workloadNet   = "10.213.88.0/24"
	outsideNet    = "10.213.99.0/24"
	relayInside   = "10.213.88.2"
	relayOutside  = "10.213.99.2"
	workloadHost  = "10.213.88.3"
	outsideHost   = "10.213.99.9"
	outsideSource = outsideHost + ":5555"
)

func newLab(t *testing.T) lab {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker")
	}
	l := lab{t: t, prefix: "relay-probe-" + strconv.Itoa(os.Getpid())}
	l.image = l.prefix + ":latest"

	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-tags", "integration", "-o", filepath.Join(dir, "probe"), ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the probe: %v\n%s", err, out)
	}
	file := "FROM scratch\nCOPY probe /probe\nENTRYPOINT [\"/probe\", \"-test.run=^TestIntegrationProbe$\", \"-test.v\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	l.docker("build", "-q", "-t", l.image, dir)
	t.Cleanup(func() { l.remove("rmi", "-f", l.image) })
	l.docker("network", "create", "--internal", "--subnet", workloadNet, l.prefix+"-workload")
	t.Cleanup(func() { l.remove("network", "rm", l.prefix+"-workload") })
	l.docker("network", "create", "--subnet", outsideNet, l.prefix+"-outside")
	t.Cleanup(func() { l.remove("network", "rm", l.prefix+"-outside") })
	return l
}

// start runs a container in the background and removes it when the test ends.
func (l lab) start(t *testing.T, name, network, address, role string, extra ...string) {
	t.Helper()
	name = l.prefix + "-" + name
	args := append([]string{
		"create", "--name", name, "--network", l.prefix + "-" + network, "--ip", address,
		"-e", roleVariable + "=" + role,
	}, extra...)
	t.Cleanup(func() { l.remove("rm", "-f", name) })
	l.docker(append(args, l.image)...)
	if name == l.prefix+"-relay" {
		l.docker("network", "connect", "--ip", relayOutside, l.prefix+"-outside", name)
	}
	l.docker("start", name)
	// The listeners report nothing when they are ready.
	time.Sleep(time.Second)
}

// run runs a container to its end and returns what it wrote.
func (l lab) run(t *testing.T, network, address, role string, extra ...string) string {
	t.Helper()
	name := l.prefix + "-once"
	args := append([]string{
		"run", "--rm", "--name", name, "--network", l.prefix + "-" + network, "--ip", address,
		"-e", roleVariable + "=" + role,
	}, extra...)
	t.Cleanup(func() { l.remove("rm", "-f", name) })
	return l.docker(append(args, l.image)...)
}

// recreate takes the relay off the workload's network and puts it back at the
// same address, which makes a new interface. The sockets are bound to the old
// one, so Run has to end and say so.
func (l lab) recreate(t *testing.T) {
	t.Helper()
	relayName, network := l.prefix+"-relay", l.prefix+"-workload"
	l.docker("network", "disconnect", network, relayName)
	l.docker("network", "connect", "--ip", relayInside, network, relayName)
	// Run looks every 5 seconds, and the probe ends with it.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", "wait", relayName).CombinedOutput(); err != nil {
		t.Fatalf("the relay goes on: %v\n%s", err, out)
	}
	const want = "the interface of the listen address was lost"
	if got := l.docker("logs", relayName); !strings.Contains(got, want) {
		t.Errorf("Run did not say why it ended:\n%s", got)
	}
}

// TestIntegrationIsolation runs the probes one after the other: they share
// names and addresses.
func TestIntegrationIsolation(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	// With reverse path filtering the kernel would drop the forged source by
	// itself, and the probes would show nothing.
	noFilter := []string{"--sysctl", "net.ipv4.conf.all.rp_filter=0", "--sysctl", "net.ipv4.conf.default.rp_filter=0"}
	relays := []struct {
		name, role string
		open       bool
	}{
		{name: "control: unprotected sockets", role: "open " + relayInside, open: true},
		{name: "the relay", role: "relay " + relayInside + " none"},
		// The source prefix lets the forged and the outside source through: the
		// binding of the sockets alone has to hold.
		{name: "the relay, binding alone", role: "relay " + relayInside + " " + outsideNet},
	}
	for _, r := range relays {
		t.Run(r.name, func(t *testing.T) {
			l.t = t
			l.start(t, "relay", "workload", relayInside, r.role, noFilter...)
			defer l.remove("rm", "-f", l.prefix+"-relay")

			// The relay is up and reachable for the workload.
			if got := l.run(t, "workload", workloadHost, "connect "+relayInside+":80"); !strings.Contains(got, "CONNECT succeeded") {
				t.Fatalf("the workload cannot connect:\n%s", got)
			}
			if got := l.run(t, "workload", workloadHost, "query "+relayInside); strings.Contains(got, "ANSWER none") {
				t.Fatalf("the workload gets no DNS answer:\n%s", got)
			}

			l.start(t, "receive", "outside", outsideHost, "receive "+outsideSource)
			if got := l.run(t, "workload", workloadHost, "forge "+outsideSource+" "+relayInside); !strings.Contains(got, "FORGED") {
				t.Fatalf("no forged datagram:\n%s", got)
			}
			l.docker("wait", l.prefix+"-receive")
			got := l.docker("logs", l.prefix+"-receive")
			l.remove("rm", "-f", l.prefix+"-receive")
			if reached := strings.Contains(got, " bytes from "); reached != r.open {
				t.Errorf("an answer reached the outside host: %t, want %t\n%s", reached, r.open, got)
			}

			got = l.run(t, "outside", outsideHost, "connect "+relayInside+":80 "+relayOutside, "--cap-add", "NET_ADMIN")
			if connected := strings.Contains(got, "CONNECT succeeded"); connected != r.open {
				t.Errorf("the outside host connected: %t, want %t\n%s", connected, r.open, got)
			}

			if !r.open {
				l.recreate(t)
			}
		})
	}
}
