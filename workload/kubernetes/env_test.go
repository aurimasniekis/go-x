package kubernetes_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/calico"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

const firstPort, lastPort = 31000, 31999

// gateway is the application's side: it listens on what it is told to.
type gateway struct {
	c *fakecluster.Cluster

	mu       sync.Mutex
	calls    []string
	attached map[string]kubernetes.Attachment // by ID/generation
	fail     map[string]func(context.Context) error
}

func (g *gateway) call(ctx context.Context, what string, a kubernetes.Attachment) error {
	key := a.ID + "/" + strconv.FormatInt(a.Generation, 10)
	g.mu.Lock()
	g.calls = append(g.calls, what+" "+key)
	fail := g.fail[what]
	g.mu.Unlock()
	if fail != nil {
		if err := fail(ctx); err != nil {
			return err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.c.Do(func(c *fakecluster.Cluster) {
		for _, f := range a.Ports {
			c.Listening[int(f.Target)] = what != "detach"
		}
	})
	if what == "detach" {
		delete(g.attached, key)
	} else {
		g.attached[key] = a
	}
	return nil
}

func (g *gateway) Attach(ctx context.Context, a kubernetes.Attachment) error {
	return g.call(ctx, "attach", a)
}

func (g *gateway) Admit(ctx context.Context, a kubernetes.Attachment) error {
	return g.call(ctx, "admit", a)
}

func (g *gateway) Detach(ctx context.Context, a kubernetes.Attachment) error {
	return g.call(ctx, "detach", a)
}

func (g *gateway) failing(what string, f func(context.Context) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fail[what] = f
}

func (g *gateway) history() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

func (g *gateway) attachment(key string) (kubernetes.Attachment, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.attached[key]
	return a, ok
}

type env struct {
	c        *fakecluster.Cluster
	gw       *gateway
	network  kubernetes.Network
	platform *kubernetes.Platform
}

var canary = netip.MustParseAddrPort("192.0.2.10:7001")

func newCluster(t testing.TB) *fakecluster.Cluster {
	t.Helper()
	c := fakecluster.New()
	t.Cleanup(c.Close)
	c.Do(func(c *fakecluster.Cluster) { c.Open[canary.String()] = true })
	return c
}

func api(c *fakecluster.Cluster) kubernetes.API { return kubernetes.API{URL: c.URL()} }

func newNetwork(t testing.TB, c *fakecluster.Cluster) *calico.Network {
	t.Helper()
	n, err := calico.New(api(c))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// platformOn builds a platform as a program would after it started.
func platformOn(t testing.TB, c *fakecluster.Cluster, gw kubernetes.Controller, n kubernetes.Network, opts ...kubernetes.Option) *kubernetes.Platform {
	t.Helper()
	all := append([]kubernetes.Option{
		kubernetes.WithCheckInterval(20 * time.Millisecond),
		kubernetes.WithLostAfter(400 * time.Millisecond),
		kubernetes.WithCallTimeout(3 * time.Second),
		kubernetes.WithGateTimeout(3 * time.Second),
		kubernetes.WithStopTimeout(time.Second),
		kubernetes.WithCanary(canary),
		kubernetes.WithGatewayIngress(),
	}, opts...)
	p, err := kubernetes.New(api(c), kubernetes.Gateway{
		Namespace: "gw", Selector: map[string]string{"app": "gateway"},
		FirstPort: firstPort, LastPort: lastPort, ClosedPort: 9999, Controller: gw,
	}, kubernetes.Namespaces{Workload: "work", Control: "ctl"}, n, "example.com/podgate:v1", all...)
	if err != nil {
		t.Fatal(err)
	}
	kubernetes.SetPoll(p, 3*time.Millisecond)
	return p
}

func newEnv(t testing.TB, opts ...kubernetes.Option) *env {
	t.Helper()
	c := newCluster(t)
	gw := &gateway{c: c, attached: map[string]kubernetes.Attachment{}, fail: map[string]func(context.Context) error{}}
	n := newNetwork(t, c)
	return &env{c: c, gw: gw, network: n, platform: platformOn(t, c, gw, n, opts...)}
}

// profile waives what a Pod cannot be shown to be refused without a
// privileged control.
func profile() isolation.Profile {
	return isolation.Profile{Waive: map[isolation.Guarantee]string{
		isolation.NoVsock: "no control for vsock in the tests",
	}}
}

func launch(id string) isolation.Launch {
	return isolation.Launch{
		ID: id, Generation: 1, Image: "example.com/app:v1", Command: []string{"app"}, DNS: true, Profile: profile(),
	}
}

func (e *env) prepare(t testing.TB, l isolation.Launch) isolation.Instance {
	t.Helper()
	in, err := e.platform.Prepare(t.Context(), l)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	return in
}

func (e *env) running(t testing.TB, l isolation.Launch) isolation.Instance {
	t.Helper()
	in := e.prepare(t, l)
	if err := in.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return in
}

// pod is the path of the workload's Pod.
func (e *env) pod(t testing.TB) string {
	t.Helper()
	for _, p := range e.c.Paths("/work/pods/") {
		return p
	}
	t.Fatal("no workload Pod")
	return ""
}

// leftovers are the objects of the platform.
func (e *env) leftovers() []string {
	var out []string
	for _, path := range e.c.Paths("/gox-") {
		// Both are kept on purpose.
		if !strings.Contains(path, "gox-default-deny") && !strings.Contains(path, "gox-control-") {
			out = append(out, path)
		}
	}
	return out
}

func refused(t testing.TB, err error, g isolation.Guarantee) {
	t.Helper()
	var r *isolation.RefusedError
	if !errors.As(err, &r) {
		t.Fatalf("got %v, want a refusal", err)
	}
	if g != "" && !slices.ContainsFunc(r.Problems, func(p isolation.Problem) bool { return p.Guarantee == g }) {
		t.Fatalf("the refusal does not name %s: %v", g, err)
	}
}

func broken(t testing.TB, in isolation.Instance) {
	t.Helper()
	select {
	case <-in.Broken():
	case <-time.After(10 * time.Second):
		t.Fatal("Broken was not closed")
	}
}

func waitFor(t testing.TB, in isolation.Instance) (int, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return in.Wait(ctx)
}
