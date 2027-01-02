package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	workloads "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/docker"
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

// relayed is a TLS client behind a real relay on loopback, which is what a
// program in a container is to the gateway. The relay has to use the port of
// the fake services, which the node's own listener has on 127.0.0.1, so it
// listens on 127.0.0.2; a machine without that address skips the test.
func relayed(t *testing.T, n *Node, gatewayAt docker.Gateway, token string, port uint16) *http.Client {
	t.Helper()
	at := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), port).String()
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
	if id, err := who(older.Token); err != nil || id != "acme/job@1" {
		t.Fatalf("identity %q, %v", id, err)
	}
	before, err := a.identity(ctx, older.Token)
	if err != nil || before.Tenant != containerTenant || before.Attributes["generation"] != "1" {
		t.Fatalf("identity %+v, %v", before, err)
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
	if err := a.revoke(ctx, containerTenant, "no-such-lease", "acme/gone@1"); err != nil {
		t.Errorf("a lease that is gone counts as revoked: %v", err)
	}
	if id, err := who(newer.Token); err != nil || id != "acme/job@2" {
		t.Errorf("the newer start lost its access: %q, %v", id, err)
	}
	audited(t, n, "the revocation", action("workload.lease.revoke"))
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
	if _, err := fake.Workload(t.Context(), "old", 1); err != nil || !strings.Contains(logs.String(), "earlier process left") {
		t.Errorf("the leftover was not swept: %v", err)
	}
	page := getPage(t, n)
	for _, want := range []string{
		"<h2>Container</h2>", "acme/container@", ": running.", "Waived: <strong>network.no_host</strong>", "rp_filter",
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
