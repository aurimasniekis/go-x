package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	workloads "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/docker"
	"github.com/aurimasniekis/go-x/workload/identity"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// stubBinaries is a helper binary for a platform that runs nothing.
type stubBinaries struct{}

func (stubBinaries) Resolve(_ context.Context, t bootstrap.Target) (bootstrap.Artifact, error) {
	content := "not a binary"
	return bootstrap.Artifact{
		Target: t, Protocol: bootstrap.Protocol, Size: int64(len(content)), SHA256: sha256.Sum256([]byte(content)),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil },
	}, nil
}

// inMemory is a containerHost whose platform isolates nothing and runs nothing.
// It notes where the gateway listens for relays.
func inMemory(platform isolation.Platform, at *docker.Gateway) func(*Config) {
	return func(c *Config) {
		c.Docker = true
		c.image = isolationtest.FakeImage
		c.containerHost = func(context.Context, string, string) (containerHost, error) {
			return containerHost{
				address:  netip.AddrFrom4([4]byte{127, 0, 0, 1}),
				binaries: stubBinaries{},
				platform: func(g docker.Gateway) (isolation.Platform, error) {
					if at != nil {
						*at = g
					}
					return platform, nil
				},
			}, nil
		}
	}
}

func objects(t *testing.T, fake *isolationtest.Fake) int {
	t.Helper()
	list, err := fake.Objects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

func TestDockerFlags(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]Config{
		"docker with follow":           {Docker: true, Follow: "http://127.0.0.1:1", FollowerToken: newSecret("x")},
		"gateway address without flag": {DockerGateway: "192.0.2.1"},
		"no network without docker":    {NoNetwork: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := run(t.Context(), cfg); !errors.Is(err, errConfig) {
				t.Errorf("run = %v, want errConfig", err)
			}
		})
	}
	if code := realMain([]string{"-docker=perhaps"}); code != 2 {
		t.Errorf("exit code %d", code)
	}
}

func TestWithoutDockerNothingChanges(t *testing.T) {
	t.Parallel()
	n, _ := start(t, func(c *Config) {
		c.containerHost = func(context.Context, string, string) (containerHost, error) {
			t.Error("the engine was asked for without -docker")
			return containerHost{}, errEngine
		}
	})
	if page := getPage(t, n); strings.Contains(page, "<h2>Container</h2>") {
		t.Error("the page shows a container")
	}
	if status, _ := onPage(t, n, "/container/close", url.Values{}); status != http.StatusBadRequest {
		t.Errorf("closing no container: %d", status)
	}
}

func TestGatewayAddress(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"127.0.0.1", "0.0.0.0", "::1", "2001:db8::1", "host.example.com"} {
		if _, err := gatewayAddress(s); !errors.Is(err, errConfig) {
			t.Errorf("%s: %v", s, err)
		}
	}
	if a, err := gatewayAddress("192.0.2.1"); err != nil || a.String() != "192.0.2.1" {
		t.Errorf("192.0.2.1: %v %v", a, err)
	}
}

// No test here may set DOCKER_HOST for the real host and run in parallel.
func TestNoUsableEngine(t *testing.T) {
	needIPv6(t)
	for name, tt := range map[string]struct{ host, want string }{
		"no socket":  {"unix:///nonexistent/docker.sock", "no usable Docker Engine"},
		"not a unix": {"tcp://192.0.2.1:2375", "DOCKER_HOST"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DOCKER_HOST", tt.host)
			_, err := Start(timeout(t), Config{
				PageAddr: "127.0.0.1:0", ProxyAddr: "127.0.0.1:0", Out: t.TempDir() + "/out", Docker: true,
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Start = %v, want %q", err, tt.want)
			}
		})
	}
}

// refusing is a platform on which one guarantee cannot be shown.
type refusing struct{ isolation.Platform }

func (refusing) Validate(context.Context, isolation.Profile) (isolation.Report, error) {
	return isolation.Report{Platform: "refusing"}, &isolation.RefusedError{Problems: []isolation.Problem{
		{Guarantee: isolation.NoDirectTCP4, Reason: "an outside listener was reached", Remedy: "use another engine"},
	}}
}

func TestRefusedContainerIsNotStarted(t *testing.T) {
	t.Parallel()
	needIPv6(t)
	fake := isolationtest.NewFake()
	cfg := Config{PageAddr: "127.0.0.1:0", ProxyAddr: "127.0.0.1:0", Out: t.TempDir() + "/out"}
	inMemory(refusing{fake}, nil)(&cfg)
	n, err := Start(timeout(t), cfg)
	if err == nil {
		n.Close()
		t.Fatal("started")
	}
	if !errors.Is(err, isolation.ErrRefused) || !strings.Contains(err.Error(), "network.no_direct_ipv4: an outside listener was reached (use another engine)") {
		t.Errorf("Start = %v, want a refusal that names the guarantee", err)
	}
	if left := objects(t, fake); left != 0 {
		t.Errorf("%d objects are left", left)
	}
}

// relays counts the relays of relayed.
var relays atomic.Uint32

// relayed is a TLS client behind a real relay on loopback, which is what a
// program in a container is to the gateway. The relay has to use the port of
// the fake services, which the node's own listener has on 127.0.0.1, so it
// listens on another address of 127.0.0.0/8; a machine without those skips the
// test.
func relayed(t *testing.T, n *Node, gatewayAt docker.Gateway, token string, port uint16) *http.Client {
	t.Helper()
	// One address per relay, so that a test can run several.
	address := netip.AddrFrom4([4]byte{127, 0, 0, byte(2 + relays.Add(1)%250)})
	at := netip.AddrPortFrom(address, port).String()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp4", at)
	if err != nil {
		t.Skipf("no second loopback address: %v", err)
	}
	relayRoots := x509.NewCertPool()
	relayRoots.AppendCertsFromPEM(gatewayAt.RootsPEM)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		err := relay.Run(ctx, relay.ClientConfig{
			Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{port},
			Gateway:      gatewayAt.Address.String(),
			TLS:          &tls.Config{RootCAs: relayRoots, ServerName: gatewayAt.ServerName, MinVersion: tls.VersionTLS13},
			Token:        func(context.Context) (string, error) { return token, nil },
			ListenStream: func(context.Context, string, string) (net.Listener, error) { return l, nil },
		})
		if ctx.Err() == nil {
			t.Errorf("relay: %v", err)
		}
	})
	t.Cleanup(func() { cancel(); running.Wait() })
	dialer := &net.Dialer{}
	transport := &http.Transport{
		TLSClientConfig: trusting(t, n, containerTenant), DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, at)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func startOf(id string, generation int64) workloads.Start {
	return workloads.Start{
		Generation: generation,
		Spec: workloads.Spec{
			ID: id, Tenant: containerTenant, Image: "example", Policies: []string{policyEgress},
			Gateway: workloads.Gateway{TLS: workloads.TLSRequired},
		},
	}
}

// The Access against the node's identity store, certificate authority and
// gateway.
func TestAccess(t *testing.T) {
	t.Parallel()
	var at docker.Gateway
	n, _ := start(t, inMemory(isolationtest.NewFake(), &at))
	a := n.access
	ctx := timeout(t)
	leases := func(id string) int {
		t.Helper()
		l, err := n.identities.List(ctx, containerTenant, id)
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}

	unknown := startOf("refused", 1)
	unknown.Spec.Policies = []string{policyEgress, "anything"}
	if _, err := a.Grant(ctx, unknown); !errors.Is(err, workloads.ErrUnknownPolicy) {
		t.Errorf("unknown policy: %v", err)
	}
	selective := startOf("refused", 2)
	selective.Spec.Gateway.TLS = workloads.TLSSelective
	if _, err := a.Grant(ctx, selective); !errors.Is(err, errNotInspecting) {
		t.Errorf("selective TLS: %v", err)
	}
	if got := leases("refused"); got != 0 {
		t.Errorf("%d leases for refused starts", got)
	}

	// Of the extra ports, the grant confirms the one that the gateway serves.
	served := n.workloads[0].network.tlsPort
	other := startOf("ports", 1)
	other.Spec.Gateway.Ports = []uint16{served, 1}
	if granted, err := a.Grant(ctx, other); err != nil || !slices.Equal(granted.Ports, []uint16{served}) {
		t.Errorf("granted ports %v, %v", granted.Ports, err)
	}

	older, err := a.Grant(ctx, startOf("job", 1))
	if err != nil {
		t.Fatal(err)
	}
	newer, err := a.Grant(ctx, startOf("job", 2))
	if err != nil {
		t.Fatal(err)
	}
	who := func(token string) (string, error) {
		id, err := a.identity(ctx, token)
		return id.ID, err
	}
	before, err := a.identity(ctx, older.Token)
	if err != nil || before.Tenant != containerTenant || before.Attributes["generation"] != "1" ||
		!strings.HasPrefix(before.ID, "acme/job@") {
		t.Fatalf("identity %+v, %v", before, err)
	}
	newerID, err := who(newer.Token)
	if err != nil || newerID == before.ID {
		t.Fatalf("the newer start is %q, the older %q, %v", newerID, before.ID, err)
	}
	// The same string on the other way in, the explicit proxy.
	if lease, err := a.lease(ctx, older.Token); err != nil || identityOf(lease).ID != before.ID {
		t.Errorf("on the proxy %q, on the relay %q, %v", identityOf(lease).ID, before.ID, err)
	}
	token, expires, err := older.Renew(ctx)
	if err != nil || token != older.Token || expires.Before(older.Expires) {
		t.Errorf("renewed to another token: %t, expires %v, %v", token != older.Token, expires, err)
	}
	if got := leases("job"); got != 2 {
		t.Errorf("%d leases after renewing", got)
	}

	// An open stream of the older start, and one of the newer.
	port := n.workloads[0].network.tlsPort
	events := serviceURL(n.workloads[0], hostEvents, "/events")
	open := func(token string) *bufio.Reader {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, events, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := relayed(t, n, at, token, port).Do(req) //nolint:contextcheck // test helpers use the test's context
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		r := bufio.NewReader(resp.Body)
		if line, err := r.ReadString('\n'); err != nil || line != "event 1\n" {
			t.Fatalf("stream: %q, %v", line, err)
		}
		return r
	}
	stream := open(older.Token)
	newerStream := open(newer.Token)

	if err := older.Revoke(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, stream); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the open stream was not cut: %v", err)
	}
	if _, err := who(older.Token); err == nil {
		t.Error("a revoked token still identifies")
	}
	if err := a.authorize(ctx, older.Token, relay.DNS, netip.AddrPort{}); err == nil {
		t.Error("a revoked token still opens streams")
	}
	if _, _, err := older.Renew(ctx); err == nil {
		t.Error("a revoked grant was renewed")
	}
	if err := older.Revoke(ctx); err != nil {
		t.Errorf("revoking again: %v", err)
	}
	if err := a.revoke(ctx, containerTenant, "no-such-lease", "acme/job@gone"); err != nil {
		t.Errorf("a lease that is gone counts as revoked: %v", err)
	}
	if id, err := who(newer.Token); err != nil || id != newerID {
		t.Errorf("the newer start lost its access: %q, %v", id, err)
	}
	if line, err := newerStream.ReadString('\n'); err != nil {
		t.Errorf("the newer start's stream was cut: %q, %v", line, err)
	}
	audited(t, n, "the revocation", action("workload.lease.revoke"))

	// Revoking the workload in the store, not through the grant, cuts too.
	if _, err := n.identities.Revoke(ctx, containerTenant, "job"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, newerStream); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("revoking the workload left a stream open: %v", err)
	}
}

// A lease of the same store that no Grant made, such as a proxy client's,
// opens nothing on the relay listener.
func TestForeignLeaseAtTheRelay(t *testing.T) {
	t.Parallel()
	var at docker.Gateway
	n, _ := start(t, inMemory(isolationtest.NewFake(), &at))
	w := n.work(t, "build-agent")
	ctx := timeout(t)
	if err := n.access.authorize(ctx, w.token, relay.TCP, netip.AddrPort{}); !errors.Is(err, errNotGranted) {
		t.Errorf("authorize = %v", err)
	}
	if _, err := n.access.identity(ctx, w.token); !errors.Is(err, errNotGranted) {
		t.Errorf("identity = %v", err)
	}
	client := relayed(t, n, at, w.token, w.network.tlsPort)
	if status, body, err := try(ctx, client, http.MethodGet, serviceURL(w, hostAPI, "/items"), ""); err == nil {
		t.Errorf("a request with it got through: %d %s", status, body)
	}
}

// failingStore does not revoke.
type failingStore struct {
	*token.MemoryStore[identity.Claims]
}

var errStoreDown = errors.New("the store is down")

func (failingStore) Revoke(context.Context, string, time.Time) error { return errStoreDown }

// Open connections are cut after the lease was revoked, so that none comes in
// between, and also when revoking failed.
func TestRevokeThenDisconnect(t *testing.T) {
	t.Parallel()
	n, _ := start(t, inMemory(isolationtest.NewFake(), nil))
	for name, broken := range map[string]bool{"store works": false, "store fails": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := timeout(t)
			memory := token.NewMemoryStore[identity.Claims]()
			var leases token.Store[identity.Claims] = memory
			if broken {
				leases = failingStore{memory}
			}
			manager, err := identity.New(memory, leases)
			if err != nil {
				t.Fatal(err)
			}
			var grant workloads.Grant
			var granted string
			var cuts []string
			a := &access{
				identities: manager, authority: n.authority, policies: map[string]bool{policyEgress: true},
				granted: func(id string) { granted = id },
				disconnect: func(id string) {
					cuts = append(cuts, id)
					if _, err := manager.Authenticate(ctx, grant.Token, netip.Addr{}); !broken && err == nil {
						t.Error("disconnected while the lease still works")
					}
				},
			}
			if grant, err = a.Grant(ctx, startOf("job", 1)); err != nil {
				t.Fatal(err)
			}
			if err := grant.Revoke(ctx); errors.Is(err, errStoreDown) != broken {
				t.Errorf("Revoke = %v", err)
			}
			if !slices.Equal(cuts, []string{granted}) {
				t.Errorf("cut %q, want %q", cuts, granted)
			}
		})
	}
}

// Names are answered for the token of the stream that asks, and for none
// without a token that works.
func TestDNSOfTheRelays(t *testing.T) {
	t.Parallel()
	var at docker.Gateway
	n, _ := start(t, inMemory(isolationtest.NewFake(), &at))
	ctx := timeout(t)
	mine, err := n.access.Grant(ctx, startOf("job", 1))
	if err != nil {
		t.Fatal(err)
	}
	other, err := n.access.Grant(ctx, startOf("job", 2))
	if err != nil {
		t.Fatal(err)
	}
	id, err := n.access.identity(ctx, mine.Token)
	if err != nil {
		t.Fatal(err)
	}
	// Only one of the two may have the git host.
	publish(t, n, docAccess, strings.Replace(string(firstAccess), `"git.example.com", `, "", 1)+`
  - id: mine
    when: action == "dns.resolve" && destination.host == "git.example.com" && subject.id == "`+id.ID+`"
    result: {effect: allow}
`)

	// Both streams stay open, so that one could be answered as the other.
	first, second := resolveOver(t, n, at, mine.Token), resolveOver(t, n, at, other.Token)
	found := func(lookup func(string) (bool, bool), name string) bool {
		ok, _ := lookup(name)
		return ok
	}
	for range 3 {
		if !found(first, hostGit) {
			t.Error("the name of the first is not answered")
		}
		if found(second, hostGit) {
			t.Error("the second was answered as the first")
		}
		if !found(second, hostAPI) {
			t.Error("the name both have is not answered")
		}
	}
	// The listener refuses these streams before any server sees them.
	refused := map[string]string{"made-up": "made-up", "foreign": n.work(t, "build-agent").token}
	if err := mine.Revoke(ctx); err != nil {
		t.Fatal(err)
	}
	refused["revoked"] = mine.Token
	for name, token := range refused {
		if _, replied := resolveRefusedOver(t, n, at, token)(hostAPI); replied {
			t.Errorf("a %s token got a reply", name)
		}
	}
	if found(first, hostAPI) {
		t.Error("a revoked token was answered on its open stream")
	}
}

// A refused stream may be reset while it is dialed. Real sockets cannot be made
// to order that timing, so the test makes the dial fail with the error such a
// reset gives: the lookup gets no reply, and other dial errors are not resets.
func TestRefusedStreamResetWhileDialling(t *testing.T) {
	t.Parallel()
	var at docker.Gateway
	start(t, inMemory(isolationtest.NewFake(), &at))
	reset := func(context.Context, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp4", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNRESET}}
	}
	if found, replied := refusedResolver(t, at, "made-up", reset)(hostAPI); found || replied {
		t.Errorf("found %t, replied %t: a stream reset while dialing got an answer", found, replied)
	}
	for name, err := range map[string]error{
		"nil":     nil,
		"refused": &net.OpError{Op: "dial", Net: "tcp4", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}},
		"other":   errors.New("dial failed"),
	} {
		if isReset(err) {
			t.Errorf("isReset(%s) = true", name)
		}
	}
	if !isReset(&net.OpError{Op: "dial", Net: "tcp4", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNRESET}}) {
		t.Error("isReset of a reset dial = false")
	}
}

// dialFunc opens a TCP connection to address.
type dialFunc func(ctx context.Context, address string) (net.Conn, error)

// dialTCP dials address over IPv4, as a workload's client does.
func dialTCP(ctx context.Context, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp4", address)
}

// resolveOver runs a relay with the token and returns a lookup that asks, over
// one TCP stream of it, whether the name has an address, and whether any reply
// came. For a token that must work, a stream that does not open fails the test.
func resolveOver(t *testing.T, n *Node, gatewayAt docker.Gateway, token string) func(name string) (found, replied bool) {
	t.Helper()
	lookup, err := openResolver(t, gatewayAt, token, dialTCP)
	if err != nil {
		t.Fatal(err)
	}
	return lookup
}

// resolveRefusedOver is resolveOver for a token that the gateway must refuse.
// The relay refuses such a stream by resetting it, and a reset that reaches the
// dialer before the dial has read that it connected makes the dial itself fail
// with "connection reset by peer". That is no reply, like any other refusal.
// Any other dial error still fails the test.
func resolveRefusedOver(t *testing.T, n *Node, gatewayAt docker.Gateway, token string) func(name string) (found, replied bool) {
	t.Helper()
	return refusedResolver(t, gatewayAt, token, dialTCP)
}

// refusedResolver is resolveRefusedOver with the dial given.
func refusedResolver(t *testing.T, gatewayAt docker.Gateway, token string, dial dialFunc) func(name string) (found, replied bool) {
	t.Helper()
	lookup, err := openResolver(t, gatewayAt, token, dial)
	if isReset(err) {
		return noReplies
	}
	if err != nil {
		t.Fatal(err)
	}
	return lookup
}

// noReplies is the lookup of a stream that never opened: it gets no reply.
func noReplies(string) (found, replied bool) { return false, false }

// isReset reports whether err is a connection reset, as a dial reports it when
// the peer's reset arrives before the dial has read that it connected.
func isReset(err error) bool { return errors.Is(err, syscall.ECONNRESET) }

// openResolver runs a relay with the token, dials its listener with dial, and
// returns the lookup of resolveOver. The error is the dial's.
func openResolver(t *testing.T, gatewayAt docker.Gateway, token string, dial dialFunc) (func(name string) (found, replied bool), error) {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relayRoots := x509.NewCertPool()
	relayRoots.AppendCertsFromPEM(gatewayAt.RootsPEM)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		err := relay.Run(ctx, relay.ClientConfig{
			Listen: netip.MustParseAddr("127.0.0.1"), DNS: true,
			Gateway:      gatewayAt.Address.String(),
			TLS:          &tls.Config{RootCAs: relayRoots, ServerName: gatewayAt.ServerName, MinVersion: tls.VersionTLS13},
			Token:        func(context.Context) (string, error) { return token, nil },
			ListenStream: func(context.Context, string, string) (net.Listener, error) { return l, nil },
			ListenPacket: func(ctx context.Context, _, _ string) (net.PacketConn, error) {
				return lc.ListenPacket(ctx, "udp4", "127.0.0.1:0")
			},
		})
		if ctx.Err() == nil {
			t.Errorf("relay: %v", err)
		}
	})
	t.Cleanup(func() { cancel(); running.Wait() })
	conn, err := dial(timeout(t), l.Addr().String())
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return func(name string) (bool, bool) {
		// A query for the A record of the name, over TCP.
		query := []byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
		for label := range strings.SplitSeq(name, ".") {
			query = append(append(query, byte(len(label))), label...)
		}
		query = append(query, 0, 0, 1, 0, 1)
		if _, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(query))), query...)); err != nil {
			return false, false
		}
		var length [2]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return false, false
		}
		answer := make([]byte, binary.BigEndian.Uint16(length[:]))
		if _, err := io.ReadFull(conn, answer); err != nil || len(answer) < 12 {
			return false, false
		}
		// No error, and at least one record.
		return answer[3]&15 == 0 && binary.BigEndian.Uint16(answer[6:8]) > 0, true
	}, nil
}

// notingPlatform notes the ports that a workload was prepared with.
type notingPlatform struct {
	isolation.Platform
	ports chan []uint16
}

func (p notingPlatform) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	p.ports <- l.Ports
	return p.Platform.Prepare(ctx, l)
}

// The relay beside a container accepts the ports of the fake services and no
// other than the runner asks for.
func TestPortsAndWaivers(t *testing.T) {
	t.Parallel()
	ports := make(chan []uint16, 1)
	n, logged := start(t, inMemory(notingPlatform{isolationtest.NewFake(), ports}, nil))
	got, want := <-ports, []uint16{80, 443, n.workloads[0].network.tlsPort}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("ports %v, want %v", got, want)
	}
	waivers := n.container.Load().report.Waivers
	if len(waivers) != 1 || waivers[0].Guarantee != isolation.NoHost {
		t.Errorf("waived %v, want %s only", waivers, isolation.NoHost)
	}
	if !strings.Contains(logged.String(), "relay listener: containers connect here") {
		t.Error("the address of the relay listener is not logged")
	}
}

func TestBrokenIsolation(t *testing.T) {
	t.Parallel()
	fake := isolationtest.NewFake()
	n, _ := start(t, inMemory(fake, nil))
	c := n.container.Load()
	// The engine is lost: the platform cannot confirm that it stopped.
	if err := fake.Disconnect(containerName, c.w.Generation()); err != nil {
		t.Fatal(err)
	}
	want := "isolation lost, access revoked; the container may still run"
	for ctx := timeout(t); !strings.Contains(c.show(ctx).State, want); {
		select {
		case <-ctx.Done():
			t.Fatalf("the page says %q", c.show(ctx).State)
		case <-time.After(10 * time.Millisecond):
		}
	}
	leases, err := n.identities.List(t.Context(), containerTenant, containerName)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range leases {
		if _, err := n.identities.Validate(t.Context(), l.ID); err == nil {
			t.Error("the lease works")
		}
	}
	fake.Reconnect(containerName, c.w.Generation())
}

func TestContainerOnThePage(t *testing.T) {
	t.Parallel()
	needIPv6(t)
	fake := isolationtest.NewFake()
	// What a process that was killed left behind.
	if _, err := fake.Prepare(t.Context(), isolation.Launch{
		ID: "old", Generation: 1, Image: isolationtest.FakeImage,
		GatewayToken: func(context.Context) (string, time.Time, error) { return "t", time.Time{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	n, logs := start(t, inMemory(fake, nil))
	c := n.container.Load()
	granted, err := n.identities.List(t.Context(), containerTenant, containerName)
	if err != nil || len(granted) != 1 || c.identity != gatewayID(granted[0]) ||
		!strings.HasPrefix(c.identity, "acme/container@") {
		t.Fatalf("the page's identity %q is not that of the lease: %v", c.identity, err)
	}
	if _, err := fake.Workload(t.Context(), "old", 1); err != nil || !strings.Contains(logs.String(), "earlier process left") {
		t.Errorf("the leftover was not swept: %v", err)
	}
	page := getPage(t, n)
	for _, want := range []string{
		"<h2>Container</h2>", "<code>" + c.identity + "</code>", ": running.", "Waived: <strong>network.no_host</strong>", "rp_filter",
		"network.no_direct_ipv4</td><td>enforced",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	// A second program with the same directory would remove this one's
	// containers.
	cfg := Config{PageAddr: "127.0.0.1:0", ProxyAddr: "127.0.0.1:0", Out: n.cfg.Out}
	inMemory(fake, nil)(&cfg)
	if second, err := Start(timeout(t), cfg); err == nil || !strings.Contains(err.Error(), "another program") {
		if second != nil {
			second.Close()
		}
		t.Errorf("a second node on one directory: %v", err)
	}

	if status, body := onPage(t, n, "/container/revoke", url.Values{}); status != http.StatusSeeOther && status != http.StatusOK {
		t.Fatalf("revoke: %d %s", status, body)
	}
	if err := c.w.RevokeError(); err != nil {
		t.Error(err)
	}
	live, err := n.identities.List(t.Context(), containerTenant, containerName)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range live {
		if _, err := n.identities.Validate(t.Context(), l.ID); err == nil {
			t.Error("the lease works after revoking")
		}
	}
	if objects(t, fake) == 0 {
		t.Error("revoking removed the container")
	}
	if page := getPage(t, n); !strings.Contains(page, ": running; revoked.") {
		t.Error("the page does not say that it is revoked")
	}
	if status, body := onPage(t, n, "/container/close", url.Values{}); status != http.StatusSeeOther && status != http.StatusOK {
		t.Fatalf("close: %d %s", status, body)
	}
	if left := objects(t, fake); left != 0 {
		t.Errorf("%d objects are left", left)
	}
	if page := getPage(t, n); !strings.Contains(page, "closed: revoked and removed") {
		t.Error("the page does not say that it is closed")
	}
}

func TestExitAndShutdownOfTheContainer(t *testing.T) {
	t.Parallel()
	fake := isolationtest.NewFake()
	n, _ := start(t, inMemory(fake, nil))
	c := n.container.Load()
	if err := fake.Exit(containerName, c.w.Generation(), 7); err != nil {
		t.Fatal(err)
	}
	for ctx := timeout(t); !strings.Contains(c.show(ctx).State, "code 7"); {
		select {
		case <-ctx.Done():
			t.Fatal("the exit is not shown")
		case <-time.After(10 * time.Millisecond):
		}
	}
	n.Close()
	if left := objects(t, fake); left != 0 {
		t.Errorf("%d objects are left", left)
	}
}
