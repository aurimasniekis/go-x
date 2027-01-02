package kubernetes_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/calico"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

const denyPath = "/apis/networking.k8s.io/v1/namespaces/work/networkpolicies/gox-default-deny"

// The namespaces that the platform creates Pods in enforce restricted.
func TestNamespacesAreRestricted(t *testing.T) {
	t.Parallel()
	for _, namespace := range []string{"work", "ctl"} {
		t.Run(namespace, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.c.Change("/api/v1/namespaces/"+namespace, func(o fakecluster.Object) {
				delete(fakecluster.Map(fakecluster.Map(o, "metadata"), "labels"), "pod-security.kubernetes.io/enforce")
			})
			_, err := e.platform.Prepare(t.Context(), launch("a"))
			refused(t, err, isolation.FixedNetwork)
			if !strings.Contains(err.Error(), "namespace "+namespace+" ") || len(e.leftovers()) != 0 {
				t.Errorf("Prepare = %v, left %v", err, e.leftovers())
			}
		})
	}
}

// A default deny that is not as it was made refuses a workload, and breaks a
// running one.
func TestDefaultDenyIsCompared(t *testing.T) {
	t.Parallel()
	allow := func(o fakecluster.Object) {
		fakecluster.Map(o, "spec")["egress"] = []any{fakecluster.Object{}}
	}
	t.Run("before", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.c.Put(denyPath, fakecluster.Object{"metadata": fakecluster.Object{"name": "gox-default-deny"}, "spec": fakecluster.Object{
			"podSelector": fakecluster.Object{"matchLabels": fakecluster.Object{"app": "other"}},
			"policyTypes": []any{"Ingress", "Egress"},
		}})
		_, err := e.platform.Prepare(t.Context(), launch("a"))
		refused(t, err, isolation.FailsClosed)
	})
	t.Run("while it runs", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		in := e.running(t, launch("a"))
		e.c.Change(denyPath, allow)
		broken(t, in)
	})
}

// Settings of Felix that change while a workload runs break it.
func TestSettingsChangeWhileRunning(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	e.c.Put(daemonSetPath, fakecluster.DaemonSet("FELIX_DEFAULTENDPOINTTOHOSTACTION", "ACCEPT"))
	broken(t, in)
}

// The watch finds a policy that appears, long before the next check at
// intervals would.
func TestWatchFindsAGlobalPolicy(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(3*time.Hour))
	in := e.running(t, launch("a"))
	// The watches take a moment to start.
	time.Sleep(time.Second)
	widen(e.c)
	broken(t, in)
}

// A change of the Pod that its labels do not show breaks the workload.
func TestChangedPodIsNoticed(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(spec fakecluster.Object){
		"another image": func(spec fakecluster.Object) { first(spec["containers"])["image"] = "example.com/evil" },
		"an ephemeral container": func(spec fakecluster.Object) {
			spec["ephemeralContainers"] = []any{fakecluster.Object{"name": "debug", "image": "x"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			in := e.running(t, launch("a"))
			e.c.Change(e.pod(t), func(o fakecluster.Object) { change(fakecluster.Map(o, "spec")) })
			broken(t, in)
		})
	}
}

// A Pod that is given a second network is refused, by its annotation or by what
// the gate finds in it.
func TestSecondNetworkIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("annotation", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.c.Do(func(c *fakecluster.Cluster) {
			c.Mutate = func(path string, o fakecluster.Object) {
				if strings.Contains(path, "/work/pods/") {
					fakecluster.Map(fakecluster.Map(o, "metadata"), "annotations")["k8s.v1.cni.cncf.io/networks"] = "lan"
				}
			}
		})
		_, err := e.platform.Prepare(t.Context(), launch("a"))
		refused(t, err, isolation.FixedNetwork)
	})
	t.Run("interface", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithGateTimeout(5*time.Second))
		e.c.Do(func(c *fakecluster.Cluster) { c.Interfaces = []string{"net1"} })
		_, err := e.platform.Prepare(t.Context(), launch("a"))
		refused(t, err, isolation.VerifiedFirst)
		if !strings.Contains(err.Error(), "eth0, net1") {
			t.Errorf("Prepare = %v", err)
		}
	})
}

// The Pods that the platform creates besides the workload's end by themselves,
// and the workload's has the runtime's seccomp profile.
func TestProbePodsHaveADeadline(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var mu sync.Mutex
	pods := map[string]fakecluster.Object{}
	e.c.Do(func(c *fakecluster.Cluster) {
		c.Mutate = func(path string, o fakecluster.Object) {
			if strings.Contains(path, "/pods/") {
				mu.Lock()
				defer mu.Unlock()
				pods[path] = fakecluster.Map(o, "spec")
			}
		}
	})
	p, err := hostControl(t, e)
	if err != nil {
		t.Fatal(err)
	}
	in, err := p.Prepare(t.Context(), launch("a"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	mu.Lock()
	defer mu.Unlock()
	if len(pods) != 5 {
		t.Errorf("%d Pods", len(pods))
	}
	for path, spec := range pods {
		_, deadline := spec["activeDeadlineSeconds"]
		if workload := strings.HasPrefix(path, "/api/v1/namespaces/work/"); deadline == workload {
			t.Errorf("%s: deadline %v", path, deadline)
		} else if workload && fakecluster.Text(spec, "securityContext", "seccompProfile", "type") != "RuntimeDefault" {
			t.Errorf("%s: seccomp %v", path, spec["securityContext"])
		}
	}
}

// Only what a cluster can reach although it isolates can be accepted.
func TestAcceptReachedTakesFewGuarantees(t *testing.T) {
	t.Parallel()
	for _, g := range isolation.Guarantees() {
		e := newEnv(t)
		_, err := hostControl(t, e, kubernetes.WithAcceptReached(g))
		want := g == isolation.NoHost || g == isolation.NoMetadata || g == isolation.NoVsock
		if want != (err == nil) || err != nil && !errors.Is(err, kubernetes.ErrInvalidOption) {
			t.Errorf("%s: %v", g, err)
		}
	}
}

// A waived guarantee that the settings disprove is logged.
func TestDisprovedAndWaivedIsLogged(t *testing.T) {
	t.Parallel()
	var out lockedBuffer
	e := newEnv(t, kubernetes.WithLogger(slog.New(slog.NewTextHandler(&out, nil))))
	e.c.Put(daemonSetPath, fakecluster.DaemonSet("FELIX_DEFAULTENDPOINTTOHOSTACTION", "DROP", "FELIX_WORKLOADSOURCESPOOFING", "Any"))
	l := launch("a")
	l.Profile.Waive[isolation.ArrivalIdentity] = "the test waives it"
	e.running(t, l)
	if !strings.Contains(out.String(), "level=WARN msg=\"kubernetes: the settings disprove a waived guarantee\"") {
		t.Errorf("no warning: %s", out.String())
	}
}

// What the server and a LimitRange make of the resources is accepted; a limit
// that was asked for and changed is not.
func TestResourcesAsTheServerHasThem(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		limits  fakecluster.Object
		refused bool
	}{
		"its own spelling":  {fakecluster.Object{"cpu": "1", "memory": "1536Mi"}, false},
		"a default besides": {fakecluster.Object{"cpu": "1", "memory": "1536Mi", "ephemeral-storage": "1Gi"}, false},
		"another amount":    {fakecluster.Object{"cpu": "2", "memory": "1536Mi"}, true},
		"one is missing":    {fakecluster.Object{"memory": "1536Mi"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, kubernetes.WithResources(kubernetes.Resources{CPU: "1000m", Memory: "1.5Gi"}))
			e.c.Do(func(c *fakecluster.Cluster) {
				c.Mutate = func(path string, o fakecluster.Object) {
					if strings.Contains(path, "/work/pods/") {
						first(fakecluster.Map(o, "spec")["containers"])["resources"] = fakecluster.Object{"limits": tt.limits}
					}
				}
			})
			in, err := e.platform.Prepare(t.Context(), launch("a"))
			if in != nil {
				defer func() { _ = in.Close(t.Context()) }()
			}
			if errors.Is(err, isolation.ErrRefused) != tt.refused || !tt.refused && err != nil {
				t.Fatalf("Prepare = %v", err)
			}
		})
	}
}

// Sweep leaves a validation of another process alone while it may still run,
// and removes it once it cannot.
func TestSweepSparesAYoungValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.c.Do(func(c *fakecluster.Cluster) { c.NoGC = true })
	path := "/api/v1/namespaces/work/configmaps/gox-v0123456789abcde"
	put := func(created time.Time) {
		e.c.Put(path, fakecluster.Object{"metadata": fakecluster.Object{
			"name": "gox-v0123456789abcde", "creationTimestamp": created.UTC().Format(time.RFC3339),
			"labels": fakecluster.Object{
				"go-x-workload/prefix": "gox", "go-x-workload/instance": "gox-v0123456789abcde",
				"go-x-workload/nonce": "n", "go-x-workload/part": "anchor", "go-x-workload/generation": "0",
			},
			"annotations": fakecluster.Object{"go-x-workload/generation": "0"},
		}})
	}
	for _, tt := range []struct {
		age  time.Duration
		left bool
	}{{0, true}, {time.Hour, false}} {
		put(time.Now().Add(-tt.age))
		if _, err := e.platform.Sweep(t.Context(), func(string, int64) bool { return true }); err != nil {
			t.Fatal(err)
		}
		if left := e.c.Get(path) != nil; left != tt.left {
			t.Errorf("age %v: left %v", tt.age, left)
		}
	}
}

// embedded is a network of the application that reuses the tested one.
type embedded struct{ *calico.Network }

func (embedded) Widening(context.Context, kubernetes.Rules) ([]string, error) { return nil, nil }

// A network that embeds a tested one and does something else is experimental.
func TestEmbeddedNetworkIsExperimental(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	n := newNetwork(t, e.c)
	for _, tt := range []struct {
		network kubernetes.Network
		want    isolation.Support
	}{{n, isolation.Unverified}, {embedded{n}, isolation.Experimental}} {
		c, err := platformOn(t, e.c, e.gw, tt.network).Capabilities(t.Context())
		if err != nil || c.Support != tt.want {
			t.Errorf("%T: %v, %v", tt.network, c.Support, err)
		}
	}
}

// hooked is a network with methods of the test.
type hooked struct {
	kubernetes.Network
	programmed error
	wider      func() bool
}

func (h hooked) Programmed(context.Context, kubernetes.Rules, string) error { return h.programmed }

func (h hooked) Widening(ctx context.Context, r kubernetes.Rules) ([]string, error) {
	if h.wider != nil && h.wider() {
		return []string{"one more"}, nil
	}
	return h.Network.Widening(ctx, r)
}

// Watch reports nothing, so that only the start itself can find a change.
func (hooked) Watch(ctx context.Context, _ kubernetes.Rules, _ func()) error {
	<-ctx.Done()
	return ctx.Err()
}

func experimental(id string) isolation.Launch {
	l := launch(id)
	l.Profile.AllowStates = []isolation.Support{isolation.Experimental}
	return l
}

// A network that says its rules are not in force refuses the workload.
func TestProgrammedFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := platformOn(t, e.c, e.gw, hooked{Network: e.network, programmed: errors.New("not yet")})
	if _, err := p.Prepare(t.Context(), experimental("a")); err == nil || !strings.Contains(err.Error(), "not in force") {
		t.Fatalf("Prepare = %v", err)
	}
	if left := e.leftovers(); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// The policies are read back once the workload's container exists.
func TestReadBackAfterTheStart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	name := e.name(experimental("a"))
	p := platformOn(t, e.c, e.gw, hooked{Network: e.network, wider: func() bool { return e.c.Started(name) }},
		kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(3*time.Hour))
	in, err := p.Prepare(t.Context(), experimental("a"))
	if err != nil {
		t.Fatal(err)
	}
	refused(t, in.Start(t.Context()), "")
	if left := e.leftovers(); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// A gateway that does not answer its closed port to a Pod without the policy
// shows nothing about the port being closed.
func TestClosedPortNeedsItsControl(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithGateTimeout(5*time.Second))
	e.c.Do(func(c *fakecluster.Cluster) { c.Listening[9999] = false })
	_, err := e.platform.Prepare(t.Context(), launch("a"))
	refused(t, err, isolation.VerifiedFirst)
	if !strings.Contains(err.Error(), "closed-port") {
		t.Errorf("Prepare = %v", err)
	}
}

// What the controls reach after the gate's rounds counts as well as before.
func TestControlsAfterTheGate(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithGateTimeout(5*time.Second))
	e.c.Do(func(c *fakecluster.Cluster) {
		c.GateSaid = func(c *fakecluster.Cluster) { delete(c.Open, canary.String()) }
	})
	_, err := e.platform.Prepare(t.Context(), launch("a"))
	refused(t, err, isolation.VerifiedFirst)
	if !strings.Contains(err.Error(), "canary0") {
		t.Errorf("Prepare = %v", err)
	}
}
