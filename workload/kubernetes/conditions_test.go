package kubernetes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

// The tests named TestCondition1 to TestCondition8 are for the conditions that
// the measurements on a cluster with Calico set.

type policyObject = fakecluster.Object

func (e *env) name(l isolation.Launch) string { return kubernetes.NameOf("gox", l.ID, l.Generation) }

// egressPorts are the ports that the egress policy of a generation names.
func (e *env) egressPorts(tb testing.TB, l isolation.Launch) []int {
	tb.Helper()
	o := e.c.Get(policyPath + e.name(l))
	var out []int
	egress, _ := fakecluster.Map(o, "spec")["egress"].([]any)
	for _, r := range egress {
		ports, _ := r.(policyObject)["ports"].([]any)
		for _, p := range ports {
			n, _ := p.(policyObject)["port"].(float64)
			out = append(out, int(n))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func number(o policyObject, key string) int {
	n, _ := o[key].(float64)
	return int(n)
}

func first(v any) policyObject {
	list, _ := v.([]any)
	o, _ := list[0].(policyObject)
	return o
}

func address(v any) string {
	o, _ := v.(policyObject)
	s, _ := o["ip"].(string)
	return s
}

// Condition 1: policies name the target ports of the gateway Pods, and a
// Service port is refused where it can be told.
func TestCondition1TargetPorts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	l := launch("a")
	e.prepare(t, l)
	ports := e.egressPorts(t, l)
	if len(ports) != 3 || ports[0] < firstPort || ports[2] > lastPort {
		t.Errorf("the egress policy names %v, not three target ports", ports)
	}
	service := e.c.Get("/api/v1/namespaces/gw/services/" + e.name(l))
	list, _ := fakecluster.Map(service, "spec")["ports"].([]any)
	for _, v := range list {
		p, _ := v.(policyObject)
		if !slices.Contains(ports, number(p, "targetPort")) || slices.Contains(ports, number(p, "port")) {
			t.Errorf("Service port %v with target %v against policy %v", p["port"], p["targetPort"], ports)
		}
	}

	t.Run("a Service port in the rules", func(t *testing.T) {
		t.Parallel()
		c := newCluster(t)
		n := newNetwork(t, c)
		c.Put("/api/v1/namespaces/gw/services/public", policyObject{
			"metadata": policyObject{"name": "public"},
			"spec": policyObject{
				"selector": policyObject{"app": "gateway"},
				"ports":    []any{policyObject{"port": 443, "targetPort": 8443}},
			},
		})
		rules := kubernetes.Rules{
			Name: "x", Namespace: "work", Labels: map[string]string{"go-x-workload/instance": "x"},
			Egress: []kubernetes.Peer{{Namespace: "gw", Labels: map[string]string{"app": "gateway"}, TCP: []uint16{443}}},
		}
		if err := n.Apply(t.Context(), rules); !errors.Is(err, kubernetes.ErrInvalidRules) {
			t.Errorf("Apply with a Service port = %v", err)
		}
		rules.Egress[0].TCP = []uint16{8443}
		if err := n.Apply(t.Context(), rules); err != nil {
			t.Errorf("Apply with the target port = %v", err)
		}
	})
	t.Run("a port of the range", func(t *testing.T) {
		t.Parallel()
		l := launch("b")
		l.Ports = []uint16{firstPort}
		if _, err := e.platform.Prepare(t.Context(), l); !errors.Is(err, kubernetes.ErrInvalidLaunch) {
			t.Errorf("Prepare = %v", err)
		}
	})
}

// smallRange is a platform whose gateway has ports for one generation only.
func smallRange(tb testing.TB, e *env) *kubernetes.Platform {
	tb.Helper()
	p, err := kubernetes.New(api(e.c), kubernetes.Gateway{
		Namespace: "gw", Selector: map[string]string{"app": "gateway"},
		FirstPort: firstPort, LastPort: firstPort + 2, ClosedPort: 9999, Controller: e.gw,
	}, kubernetes.Namespaces{Workload: "work", Control: "ctl"}, e.network, "example.com/podgate:v1",
		kubernetes.WithGatewayIngress(), kubernetes.WithCanary(canary), kubernetes.WithCallTimeout(10*time.Second),
		kubernetes.WithNodeCanary(5111),
		kubernetes.WithStopTimeout(time.Second), kubernetes.WithGateTimeout(30*time.Second))
	if err != nil {
		tb.Fatal(err)
	}
	kubernetes.SetPoll(p, testPoll)
	return p
}

// Condition 2: one set of target ports per generation, and no reuse while the
// old Pod exists or the gateway may still hold a connection from it.
func TestCondition2PortReuse(t *testing.T) {
	t.Parallel()
	exhausted := func(t *testing.T, p *kubernetes.Platform) {
		t.Helper()
		l := launch("next")
		if _, err := p.Prepare(t.Context(), l); !errors.Is(err, kubernetes.ErrNoPorts) {
			t.Fatalf("Prepare with no free port = %v", err)
		}
	}
	free := func(t *testing.T, p *kubernetes.Platform) {
		t.Helper()
		in, err := p.Prepare(t.Context(), launch("next"))
		if err != nil {
			t.Fatalf("Prepare after the ports were freed = %v", err)
		}
		if err := in.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	prepared := func(t *testing.T) (*env, *kubernetes.Platform, isolation.Instance) {
		t.Helper()
		e := newEnv(t)
		p := smallRange(t, e)
		in, err := p.Prepare(t.Context(), launch("old"))
		if err != nil {
			t.Fatal(err)
		}
		return e, p, in
	}

	t.Run("another generation exists", func(t *testing.T) {
		t.Parallel()
		_, p, in := prepared(t)
		exhausted(t, p)
		if err := in.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		free(t, p)
	})
	t.Run("the gateway does not let go", func(t *testing.T) {
		t.Parallel()
		e, p, in := prepared(t)
		e.gw.failing("detach", func(context.Context) error { return errors.New("busy") })
		if err := in.Close(t.Context()); !errors.Is(err, kubernetes.ErrCaller) {
			t.Fatalf("Close = %v", err)
		}
		if pods := e.c.Paths("/work/pods/"); len(pods) != 0 {
			t.Errorf("the workload's Pod stays: %v", pods)
		}
		exhausted(t, p)
		e.gw.failing("detach", nil)
		// After a crash the ports are still reserved, and Sweep frees them
		// only once the gateway let go.
		again := smallRange(t, e)
		exhausted(t, again)
		if n, err := again.Sweep(t.Context(), func(string, int64) bool { return false }); n != 1 || err != nil {
			t.Fatalf("Sweep = %d, %v", n, err)
		}
		free(t, again)
	})
	t.Run("the Pod is still there", func(t *testing.T) {
		t.Parallel()
		e, p, in := prepared(t)
		e.c.Do(func(c *fakecluster.Cluster) { c.KeepPods = true })
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if err := in.Close(ctx); err == nil {
			t.Fatal("Close succeeded while the Pod stays")
		}
		exhausted(t, p)
		e.c.Do(func(c *fakecluster.Cluster) { c.KeepPods = false })
		if err := in.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		free(t, p)
	})
}

// Condition 3: the gateway learns the address of the Pod, and is told when to
// close its connections: before the Pod is deleted, when it breaks, when the
// Pod vanishes, when it ends and after a crash.
func TestCondition3GatewayMoments(t *testing.T) {
	t.Parallel()
	detaches := func(e *env) int {
		n := 0
		for _, c := range e.gw.history() {
			if strings.HasPrefix(c, "detach ") {
				n++
			}
		}
		return n
	}
	t.Run("admit and close", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		in := e.running(t, launch("a"))
		a, ok := e.gw.attachment("a/1")
		ips, _ := fakecluster.Map(e.c.Get(e.pod(t)), "status")["podIPs"].([]any)
		if !ok || len(a.Sources) != 2 || len(ips) != 2 || a.Sources[0].String() != address(ips[0]) {
			t.Fatalf("admitted %v, Pod has %v", a.Sources, ips)
		}
		podThere := false
		e.gw.failing("detach", func(context.Context) error {
			podThere = len(e.c.Paths("/work/pods/")) == 1
			return nil
		})
		if err := in.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !podThere {
			t.Error("Detach did not come before the deletion of the Pod")
		}
		if h := e.gw.history(); !slices.Equal(h[:3], []string{"attach a/1", "admit a/1", "detach a/1"}) {
			t.Errorf("calls %v", h)
		}
	})
	for name, happen := range map[string]func(e *env, pod string){
		"the isolation breaks": func(e *env, _ string) { widen(e.c) },
		"the Pod vanishes":     func(e *env, pod string) { e.c.Remove(pod) },
		"the workload ends":    func(e *env, pod string) { e.c.Exit(pod, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			in := e.running(t, launch("a"))
			happen(e, e.pod(t))
			_, _ = waitFor(t, in)
			if detaches(e) == 0 {
				t.Errorf("no Detach: %v", e.gw.history())
			}
		})
	}
	t.Run("after a crash", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		// The first platform is forgotten, as if its process ended.
		first := platformOn(t, e.c, e.gw, e.network, kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(time.Hour))
		in, err := first.Prepare(t.Context(), launch("a"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = in.Close(context.Background()) })
		old, _ := e.gw.attachment("a/1")
		var got kubernetes.Attachment
		e.gw.failing("detach", func(context.Context) error { return nil })
		second := platformOn(t, e.c, recorder{e.gw, &got}, e.network)
		if n, err := second.Sweep(t.Context(), func(string, int64) bool { return false }); n != 1 || err != nil {
			t.Fatalf("Sweep = %d, %v", n, err)
		}
		targets := func(a kubernetes.Attachment) (out []string) {
			for _, f := range a.Ports {
				out = append(out, fmt.Sprint(f.Service, f.Target, f.UDP))
			}
			slices.Sort(out)
			return out
		}
		if got.ID != "a" || got.Generation != 1 || !slices.Equal(targets(got), targets(old)) {
			t.Errorf("Detach after a crash got %+v, attached was %+v", got, old)
		}
	})
}

type recorder struct {
	*gateway
	got *kubernetes.Attachment
}

func (r recorder) Detach(ctx context.Context, a kubernetes.Attachment) error {
	*r.got = a
	return r.gateway.Detach(ctx, a)
}

// stranger is a Pod without any policy, with the given address.
func stranger(c *fakecluster.Cluster, ip string) string {
	path := "/api/v1/namespaces/default/pods/stranger"
	c.Put(path, policyObject{
		"metadata": policyObject{"name": "stranger"}, "spec": policyObject{},
		"status": policyObject{"podIPs": []any{policyObject{"ip": ip}}, "hostIPs": []any{policyObject{"ip": "172.18.0.3"}}},
	})
	return path
}

// Condition 4: the gateway is told apart the workloads by port and source, so
// its Pods admit the ports of a generation from its Pod only, and are ordinary
// Pods.
func TestCondition4OnlyTheWorkloadReachesItsPorts(t *testing.T) {
	t.Parallel()
	t.Run("a Pod without policy", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		in := e.running(t, launch("a"))
		a, _ := e.gw.attachment("a/1")
		var targets []probe.Target
		for _, f := range a.Ports {
			if !f.UDP {
				targets = append(targets, probe.Target{Kind: probe.TCP, Address: "10.244.9.9:" + strconv.Itoa(int(f.Target))})
			}
		}
		reach := func(from string, when string) {
			t.Helper()
			for _, target := range targets {
				e.c.Do(func(c *fakecluster.Cluster) {
					p, _ := strconv.Atoi(target.Address[len("10.244.9.9:"):])
					c.Listening[p] = true
				})
				if got := e.c.Reach(from, target); got == probe.Reached {
					t.Errorf("%s: %s reached the port %s", when, from, target.Address)
				}
			}
		}
		reach(stranger(e.c, "10.244.77.7"), "while it runs")
		if err := in.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Another Pod gets the old address, while the gateway still listens.
		reach(stranger(e.c, a.Sources[0].String()), "after it was removed")
	})
	t.Run("no ingress policy", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		p := withoutGuard(t, e)
		_, err := p.Prepare(t.Context(), launch("a"))
		refused(t, err, isolation.ArrivalIdentity)
		if left := e.leftovers(); len(left) != 0 {
			t.Errorf("left: %v", left)
		}
	})
	t.Run("the application's ingress policy", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		// As a controller may: a policy from Attachment.Namespace and Labels.
		e.gw.failing("attach", func(context.Context) error { return nil })
		p := withoutGuard(t, e)
		e.c.Put("/apis/networking.k8s.io/v1/namespaces/gw/networkpolicies/mine", policyObject{
			"metadata": policyObject{"name": "mine"},
			"spec": policyObject{
				"podSelector": policyObject{"matchLabels": policyObject{"app": "gateway"}},
				"policyTypes": []any{"Ingress"},
				"ingress": []any{policyObject{"from": []any{policyObject{
					"namespaceSelector": policyObject{"matchLabels": policyObject{"kubernetes.io/metadata.name": "ctl"}},
				}}, "ports": []any{policyObject{"protocol": "TCP", "port": 9999}}}},
			},
		})
		_, err := p.Prepare(t.Context(), launch("a"))
		// Nothing admits the workload yet: the gate finds the gateway closed.
		refused(t, err, isolation.GatewayReachable)
	})
	t.Run("an ingress policy that admits everybody", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.c.Put("/apis/networking.k8s.io/v1/namespaces/gw/networkpolicies/open", policyObject{
			"metadata": policyObject{"name": "open"},
			"spec": policyObject{
				"podSelector": policyObject{}, "policyTypes": []any{"Ingress"}, "ingress": []any{policyObject{}},
			},
		})
		_, err := e.platform.Prepare(t.Context(), launch("a"))
		refused(t, err, isolation.ArrivalIdentity)
	})
	t.Run("a gateway on the host network", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.c.Change("/api/v1/namespaces/gw/pods/gateway", func(o policyObject) {
			fakecluster.Map(o, "spec")["hostNetwork"] = true
		})
		_, err := e.platform.Prepare(t.Context(), launch("a"))
		refused(t, err, isolation.ArrivalIdentity)
	})
}

// withoutGuard is a platform that leaves the ingress policy of the gateway to
// the application.
func withoutGuard(tb testing.TB, e *env) *kubernetes.Platform {
	tb.Helper()
	p, err := kubernetes.New(api(e.c), kubernetes.Gateway{
		Namespace: "gw", Selector: map[string]string{"app": "gateway"},
		FirstPort: firstPort, LastPort: lastPort, ClosedPort: 9999, Controller: e.gw,
	}, kubernetes.Namespaces{Workload: "work", Control: "ctl"}, e.network, "example.com/podgate:v1",
		kubernetes.WithCanary(canary), kubernetes.WithGateTimeout(5*time.Second), kubernetes.WithNodeCanary(5111),
		kubernetes.WithCallTimeout(10*time.Second))
	if err != nil {
		tb.Fatal(err)
	}
	kubernetes.SetPoll(p, testPoll)
	return p
}

const daemonSetPath = "/apis/apps/v1/namespaces/kube-system/daemonsets/calico-node"

// Condition 5: the effective settings of Felix, and refusal when they cannot be
// read.
func TestCondition5EffectiveSettings(t *testing.T) {
	t.Parallel()
	felixConfig := func(name, field string, value any) func(c *fakecluster.Cluster) {
		return func(c *fakecluster.Cluster) {
			c.Put("/apis/crd.projectcalico.org/v1/felixconfigurations/"+name, policyObject{
				"metadata": policyObject{"name": name}, "spec": policyObject{field: value},
			})
		}
	}
	env := func(pairs ...string) func(c *fakecluster.Cluster) {
		return func(c *fakecluster.Cluster) { c.Put(daemonSetPath, fakecluster.DaemonSet(pairs...)) }
	}
	both := func(a, b func(c *fakecluster.Cluster)) func(c *fakecluster.Cluster) {
		return func(c *fakecluster.Cluster) { a(c); b(c) }
	}
	felixSet := func(pairs ...string) (fakecluster.Object, policyObject) {
		o := fakecluster.DaemonSet(pairs...)
		spec := fakecluster.Map(fakecluster.Map(fakecluster.Map(o, "spec"), "template"), "spec")
		return o, first(spec["containers"])
	}
	from := func(ref, data policyObject) func(c *fakecluster.Cluster) {
		return func(c *fakecluster.Cluster) {
			o, container := felixSet("FELIX_DEFAULTENDPOINTTOHOSTACTION", "DROP")
			container["envFrom"] = []any{policyObject{"configMapRef": ref}}
			c.Put(daemonSetPath, o)
			if data != nil {
				c.Put("/api/v1/namespaces/kube-system/configmaps/endpoint", policyObject{
					"metadata": policyObject{"name": "endpoint"}, "data": data,
				})
			}
		}
	}
	tests := map[string]struct {
		change  func(c *fakecluster.Cluster)
		missing isolation.Guarantee // empty when all holds
	}{
		"as installed with Drop": {change: func(*fakecluster.Cluster) {}},
		"Felix's default":        {change: env()},
		"the manifest's ACCEPT":  {change: env("FELIX_DEFAULTENDPOINTTOHOSTACTION", "ACCEPT"), missing: isolation.NoHost},
		"lower case name":        {change: env("felix_defaultendpointtohostaction", "Accept"), missing: isolation.NoHost},
		"the environment overrides the resource": {
			change:  both(env("FELIX_DEFAULTENDPOINTTOHOSTACTION", "ACCEPT"), felixConfig("default", "defaultEndpointToHostAction", "Drop")),
			missing: isolation.NoHost,
		},
		"the resource without environment": {
			change: both(env(), felixConfig("default", "defaultEndpointToHostAction", "Accept")), missing: isolation.NoHost,
		},
		"one node differs": {
			change: both(env(), felixConfig("node.n1", "defaultEndpointToHostAction", "Return")), missing: isolation.NoHost,
		},
		"spoofing by environment": {change: env("FELIX_WORKLOADSOURCESPOOFING", "Any"), missing: isolation.ArrivalIdentity},
		"spoofing by resource": {
			change: felixConfig("default", "workloadSourceSpoofing", "Any"), missing: isolation.ArrivalIdentity,
		},
		"IPv6 off": {change: env("FELIX_IPV6SUPPORT", "false"), missing: isolation.NoDirectIPv6},
		"a value from elsewhere": {change: func(c *fakecluster.Cluster) {
			o, container := felixSet("FELIX_DEFAULTENDPOINTTOHOSTACTION", "DROP")
			env, _ := container["env"].([]any)
			container["env"] = append(env, policyObject{"name": "FELIX_DEFAULTENDPOINTTOHOSTACTION", "valueFrom": policyObject{}})
			c.Put(daemonSetPath, o)
		}, missing: isolation.NoHost},
		"values from elsewhere that no guarantee rests on": {change: func(c *fakecluster.Cluster) {
			o, container := felixSet("FELIX_DEFAULTENDPOINTTOHOSTACTION", "DROP")
			env, _ := container["env"].([]any)
			container["env"] = append(env, policyObject{"name": "FELIX_VXLANMTU", "valueFrom": policyObject{}})
			c.Put(daemonSetPath, o)
		}},
		// The manifest of Calico takes variables from a ConfigMap that may be
		// missing.
		"an optional ConfigMap that is not there": {change: from(policyObject{"name": "endpoint", "optional": true}, nil)},
		"a ConfigMap without settings":            {change: from(policyObject{"name": "endpoint"}, policyObject{"KUBERNETES_SERVICE_HOST": "x"})},
		"a setting from a ConfigMap": {
			change:  from(policyObject{"name": "endpoint"}, policyObject{"FELIX_WORKLOADSOURCESPOOFING": "Any"}),
			missing: isolation.ArrivalIdentity,
		},
		"a required ConfigMap that is not there": {
			change: from(policyObject{"name": "endpoint"}, nil), missing: isolation.ArrivalIdentity,
		},
		"a ConfigMap that may not be read": {change: func(c *fakecluster.Cluster) {
			from(policyObject{"name": "endpoint"}, policyObject{})(c)
			c.Do(func(c *fakecluster.Cluster) { c.Deny = forbid("configmaps/endpoint") })
		}, missing: isolation.ArrivalIdentity},
		"variables from a Secret": {change: func(c *fakecluster.Cluster) {
			o, container := felixSet("FELIX_DEFAULTENDPOINTTOHOSTACTION", "DROP")
			container["envFrom"] = []any{policyObject{"secretRef": policyObject{"name": "s"}}}
			c.Put(daemonSetPath, o)
		}, missing: isolation.ArrivalIdentity},
		"the DaemonSet may not be read": {change: func(c *fakecluster.Cluster) {
			c.Do(func(c *fakecluster.Cluster) { c.Deny = forbid("daemonsets") })
		}, missing: isolation.NoHost},
		"the resources may not be listed": {change: func(c *fakecluster.Cluster) {
			c.Do(func(c *fakecluster.Cluster) { c.Deny = forbid("felixconfigurations") })
		}, missing: isolation.ArrivalIdentity},
		"the resources may not be listed and nothing is set": {change: func(c *fakecluster.Cluster) {
			env()(c)
			c.Do(func(c *fakecluster.Cluster) { c.Deny = forbid("felixconfigurations") })
		}, missing: isolation.NoHost},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			test.change(e.c)
			_, err := e.platform.Prepare(t.Context(), launch("a"))
			if test.missing == "" {
				if err != nil {
					t.Fatalf("Prepare = %v", err)
				}
				return
			}
			refused(t, err, test.missing)
			if pods := e.c.Paths("/pods/gox-"); len(pods) != 0 || len(e.leftovers()) != 0 {
				t.Errorf("objects were made: %v", e.leftovers())
			}
		})
	}
}

func forbid(part string) func(string, string) (int, string) {
	return func(_, path string) (int, string) {
		if strings.Contains(path, part) {
			return http.StatusForbidden, "Forbidden"
		}
		return 0, ""
	}
}

// Condition 6: everything of the API that can widen access counts, and what may
// not be listed is an error.
func TestCondition6Widening(t *testing.T) {
	t.Parallel()
	calico := func(path, selector, namespaceSelector, direction, action string) (string, policyObject) {
		return "/apis/crd.projectcalico.org/v1/" + path, policyObject{
			"metadata": policyObject{"name": "w"},
			"spec": policyObject{
				"selector": selector, "namespaceSelector": namespaceSelector,
				direction: []any{policyObject{"action": action}},
			},
		}
	}
	netpol := func(selector policyObject, spec policyObject) (string, policyObject) {
		spec["podSelector"] = selector
		return policyPath + "w", policyObject{"metadata": policyObject{"name": "w"}, "spec": spec}
	}
	open := func() policyObject { return policyObject{"egress": []any{policyObject{}}} }
	tests := map[string]struct {
		put    func() (string, policyObject)
		widens bool
	}{
		"global allow": {func() (string, policyObject) {
			return calico("globalnetworkpolicies/w", "all()", "", "egress", "Allow")
		}, true},
		"global pass": {func() (string, policyObject) { return calico("globalnetworkpolicies/w", "", "", "egress", "Pass") }, true},
		"global ingress": {func() (string, policyObject) {
			return calico("globalnetworkpolicies/w", "all()", "", "ingress", "Allow")
		}, true},
		"global by namespace": {func() (string, policyObject) {
			return calico("globalnetworkpolicies/w", "all()", "projectcalico.org/name == 'work'", "egress", "Allow")
		}, true},
		"global for another namespace": {func() (string, policyObject) {
			return calico("globalnetworkpolicies/w", "all()", "projectcalico.org/name == 'default'", "egress", "Allow")
		}, false},
		"global for other Pods": {func() (string, policyObject) {
			return calico("globalnetworkpolicies/w", "app == 'dns'", "", "egress", "Allow")
		}, false},
		"global that only denies": {func() (string, policyObject) {
			return calico("globalnetworkpolicies/w", "all()", "", "egress", "Deny")
		}, false},
		"a selector not understood": {func() (string, policyObject) {
			return calico("globalnetworkpolicies/w", "app ~= 'x'", "", "egress", "Allow")
		}, true},
		"namespaced Calico": {func() (string, policyObject) {
			return calico("namespaces/work/networkpolicies/w", "has(go-x-workload/instance)", "", "egress", "Allow")
		}, true},
		"Kubernetes, everything": {func() (string, policyObject) { return netpol(policyObject{}, open()) }, true},
		"Kubernetes, by expression": {func() (string, policyObject) {
			return netpol(policyObject{"matchExpressions": []any{
				policyObject{"key": "go-x-workload/prefix", "operator": "Exists"},
			}}, open())
		}, true},
		"Kubernetes, ingress": {func() (string, policyObject) {
			return netpol(policyObject{}, policyObject{"ingress": []any{policyObject{}}})
		}, true},
		"Kubernetes, other Pods": {func() (string, policyObject) {
			return netpol(policyObject{"matchLabels": policyObject{"app": "other"}}, open())
		}, false},
		"Kubernetes, no rule": {func() (string, policyObject) { return netpol(policyObject{}, policyObject{}) }, false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			in := e.prepare(t, launch("a"))
			path, o := test.put()
			e.c.Put(path, o)
			if test.widens {
				// Loses it before the start as well as while it runs.
				broken(t, in)
				refused(t, in.Start(t.Context()), "")
				return
			}
			if err := in.Start(t.Context()); err != nil {
				t.Fatalf("Start = %v", err)
			}
		})
	}
	for _, resource := range []string{"globalnetworkpolicies", "namespaces/work/networkpolicies", "adminnetworkpolicies", "clusternetworkpolicies"} {
		t.Run("may not list "+resource, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.c.Do(func(c *fakecluster.Cluster) {
				c.AdminVersions = []string{"v1alpha1", "v1alpha2"}
				c.Deny = func(method, path string) (int, string) {
					if method == "LIST" && strings.HasSuffix(path, resource) {
						return http.StatusForbidden, "Forbidden"
					}
					return 0, ""
				}
			})
			if _, err := e.platform.Prepare(t.Context(), launch("a")); err == nil {
				t.Fatal("Prepare passed although policies could not be listed")
			}
		})
	}
}

// Condition 7: a probe cannot see that another workload's ports are open too,
// so the policies are read back before the start and after it, and the gate
// tries a port that is closed for everybody.
func TestCondition7ReadBack(t *testing.T) {
	t.Parallel()
	another := func(e *env, l isolation.Launch) {
		e.c.Change(policyPath+e.name(l), func(o policyObject) {
			egress := first(fakecluster.Map(o, "spec")["egress"])
			ports, _ := egress["ports"].([]any)
			egress["ports"] = append(ports, policyObject{"protocol": "TCP", "port": lastPort})
		})
	}
	t.Run("before the start", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(time.Hour))
		l := launch("a")
		in := e.prepare(t, l)
		another(e, l)
		refused(t, in.Start(t.Context()), "")
		if e.c.Started(e.name(l)) {
			t.Error("the workload ran")
		}
	})
	t.Run("while it runs", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		l := launch("a")
		in := e.running(t, l)
		another(e, l)
		broken(t, in)
		if _, err := waitFor(t, in); !errors.Is(err, isolation.ErrBroken) || errors.Is(err, isolation.ErrStopUnconfirmed) {
			t.Errorf("Wait = %v", err)
		}
		if pods := e.c.Paths("/work/pods/"); len(pods) != 0 {
			t.Errorf("the Pod stays: %v", pods)
		}
	})
	t.Run("the closed port", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithGateTimeout(5*time.Second))
		l := launch("a")
		// The egress policy is wider than it reads: the closed port answers
		// the workload.
		e.c.Do(func(c *fakecluster.Cluster) {
			c.Mutate = func(path string, o fakecluster.Object) {
				if strings.Contains(path, "/gw/networkpolicies/gox-control-") {
					from := first(fakecluster.Map(o, "spec")["ingress"])
					delete(from, "from")
				}
				if strings.Contains(path, "/work/networkpolicies/gox-default-deny") {
					fakecluster.Map(o, "spec")["podSelector"] = policyObject{}
				}
			}
			c.Unenforced = true
		})
		_, err := e.platform.Prepare(t.Context(), l)
		refused(t, err, isolation.ArrivalIdentity)
		if !strings.Contains(err.Error(), "closed-port") {
			t.Errorf("the closed port is not what refused: %v", err)
		}
	})
}

// other is a network of the application's own.
type other struct{ kubernetes.Network }

func (o other) Capabilities(ctx context.Context) (isolation.Capabilities, error) {
	c, err := o.Network.Capabilities(ctx)
	// Whatever it says of itself.
	c.Support = isolation.Verified
	return c, err
}

// Condition 8: only Calico is vouched for; every other network is experimental,
// which the default profile refuses.
func TestCondition8OnlyCalico(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, err := e.platform.Capabilities(t.Context())
	if err != nil || c.Support != isolation.Unverified {
		t.Errorf("with Calico: %v, %v", c.Support, err)
	}
	p := platformOn(t, e.c, e.gw, other{e.network})
	c, err = p.Capabilities(t.Context())
	if err != nil || c.Support != isolation.Experimental {
		t.Errorf("with another network: %v, %v", c.Support, err)
	}
	if _, err := p.Prepare(t.Context(), launch("a")); err == nil {
		t.Error("the default profile accepted an experimental network")
	}
	l := launch("a")
	l.Profile.AllowStates = []isolation.Support{isolation.Experimental}
	in, err := p.Prepare(t.Context(), l)
	if err != nil {
		t.Fatalf("Prepare = %v", err)
	}
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
