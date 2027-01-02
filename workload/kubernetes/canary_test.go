package kubernetes_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

func finding(t *testing.T, r isolation.Report, g isolation.Guarantee) isolation.Finding {
	t.Helper()
	for _, f := range r.Findings {
		if f.Guarantee == g {
			return f
		}
	}
	t.Fatalf("no finding for %s", g)
	return isolation.Finding{}
}

// A canary that the control does not see answering before and after the probe
// shows nothing: network.no_host is unknown, never enforced.
func TestNodeCanaryUnknown(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*fakecluster.Cluster){
		// The workload runs on n1.
		"on the wrong node":               func(c *fakecluster.Cluster) { delete(c.NodeCanaries, "172.18.0.2:5111") },
		"stops between control and probe": func(c *fakecluster.Cluster) { c.CanaryStops = true },
		"nobody can reach it":             func(c *fakecluster.Cluster) { clear(c.NodeCanaries) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.c.Do(change)
			report, err := e.platform.Validate(t.Context(), profile())
			if f := finding(t, report, isolation.NoHost); f.Level != isolation.Unknown {
				t.Errorf("no_host = %s (%s), %v", f.Level, f.Detail, err)
			}
			if _, err := e.platform.Prepare(t.Context(), launch("web")); !errors.Is(err, isolation.ErrRefused) {
				t.Errorf("Prepare = %v", err)
			}
		})
	}
}

// hostControl is a platform that runs its own canary, and has no operator's.
func hostControl(t *testing.T, e *env, opts ...kubernetes.Option) (*kubernetes.Platform, error) {
	t.Helper()
	p, err := kubernetes.New(api(e.c), kubernetes.Gateway{
		Namespace: "gw", Selector: map[string]string{"app": "gateway"},
		FirstPort: firstPort, LastPort: lastPort, ClosedPort: 9999, Controller: e.gw,
	}, kubernetes.Namespaces{Workload: "work", Control: "ctl"}, e.network, "example.com/podgate:v1",
		append([]kubernetes.Option{
			kubernetes.WithGatewayIngress(), kubernetes.WithCanary(canary), kubernetes.WithHostControl("host"),
			kubernetes.WithGateTimeout(3 * time.Second), kubernetes.WithCallTimeout(3 * time.Second),
			kubernetes.WithStopTimeout(time.Second),
		}, opts...)...)
	if err == nil {
		kubernetes.SetPoll(p, 3*time.Millisecond)
	}
	return p, err
}

// The canary of the platform runs on the workload's node, on the host network
// and with nothing else, answers only the value of this start, and is gone
// when the checks are done.
func TestHostControlCanary(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p, err := hostControl(t, e)
	if err != nil {
		t.Fatal(err)
	}
	in, err := p.Prepare(t.Context(), launch("web"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(t.Context()) })
	f := finding(t, in.Report(), isolation.NoHost)
	if f.Level != isolation.Enforced || !slices.Contains(f.Probes, "udp") || !slices.Contains(f.Probes, "bound_connect") {
		t.Errorf("no_host = %s %v %s", f.Level, f.Probes, f.Detail)
	}
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var canaries []fakecluster.Object
	e.c.Do(func(c *fakecluster.Cluster) { canaries = slices.Clone(c.Canaries) })
	if len(canaries) != 2 {
		t.Fatalf("%d canaries for Prepare and Start", len(canaries))
	}
	var values []string
	for _, o := range canaries {
		if ns := fakecluster.Text(o, "metadata", "namespace"); ns != "host" {
			t.Errorf("namespace %q", ns)
		}
		data, err := json.Marshal(o["spec"])
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			`"hostNetwork":true`, `"nodeName":"n1"`, `"activeDeadlineSeconds":7`, `"automountServiceAccountToken":false`,
			`"readOnlyRootFilesystem":true`, `"runAsNonRoot":true`, `"drop":["ALL"]`, `"--listen","172.18.0.2"`,
		} {
			if !strings.Contains(string(data), want) {
				t.Errorf("no %s in %s", want, data)
			}
		}
		if strings.Contains(string(data), `"add"`) {
			t.Errorf("a capability is added: %s", data)
		}
		_, value, _ := strings.Cut(string(data), `"--value","`)
		values = append(values, value[:32])
	}
	if values[0] == values[1] {
		t.Error("both starts had the same value")
	}
	if left := e.c.Paths("/host/pods/"); len(left) != 0 {
		t.Errorf("Pods are left: %v", left)
	}
}

func TestNodeCanaryOptions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for name, opts := range map[string][]kubernetes.Option{
		"both canaries": {kubernetes.WithNodeCanary(5111)},
		"port 0":        {kubernetes.WithNodeCanary(0)},
	} {
		if _, err := hostControl(t, e, opts...); !errors.Is(err, kubernetes.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// With neither canary network.no_host is partial, says both ways out, and the
// default profile refuses.
func TestNoNodeCanary(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p, err := kubernetes.New(api(e.c), kubernetes.Gateway{
		Namespace: "gw", Selector: map[string]string{"app": "gateway"},
		FirstPort: firstPort, LastPort: lastPort, ClosedPort: 9999, Controller: e.gw,
	}, kubernetes.Namespaces{Workload: "work", Control: "ctl"}, e.network, "example.com/podgate:v1",
		kubernetes.WithGatewayIngress(), kubernetes.WithCanary(canary), kubernetes.WithStopTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	kubernetes.SetPoll(p, 3*time.Millisecond)
	report, err := p.Validate(t.Context(), profile())
	f := finding(t, report, isolation.NoHost)
	if !errors.Is(err, isolation.ErrRefused) || f.Level != isolation.Partial ||
		!strings.Contains(f.Detail, "WithHostControl") || !strings.Contains(f.Detail, "WithNodeCanary") {
		t.Errorf("no_host = %s (%s), %v", f.Level, f.Detail, err)
	}
}
