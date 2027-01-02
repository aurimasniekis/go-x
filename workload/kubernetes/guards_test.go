package kubernetes_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/calico"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

const calicoCRD = "/apis/crd.projectcalico.org/v1"

func object(name, namespace string, labels, spec fakecluster.Object) fakecluster.Object {
	return fakecluster.Object{
		"metadata": fakecluster.Object{"name": name, "namespace": namespace, "labels": labels}, "spec": spec,
	}
}

// What Calico reads besides policies widens them: a default tier that passes,
// and network sets that the selector of a peer matches.
func TestTiersAndNetworkSets(t *testing.T) {
	t.Parallel()
	nets := fakecluster.Object{"nets": []any{"0.0.0.0/0"}}
	gateway := fakecluster.Object{"app": "gateway", "projectcalico.org/orchestrator": "k8s"}
	byLabel := fakecluster.Object{"app": "gateway", "pcns.kubernetes.io/metadata.name": "gw"}
	for name, tt := range map[string]struct {
		path    string
		object  fakecluster.Object
		refused bool
	}{
		"the default tier passes": {
			calicoCRD + "/tiers/default", object("default", "", nil, fakecluster.Object{"defaultAction": "Pass"}), true,
		},
		"the default tier denies": {
			calicoCRD + "/tiers/default", object("default", "", nil, fakecluster.Object{"defaultAction": "Deny"}), false,
		},
		"another tier passes": {
			calicoCRD + "/tiers/kube-admin", object("kube-admin", "", nil, fakecluster.Object{"defaultAction": "Pass"}), false,
		},
		"a set in the namespace of the gateway": {
			calicoCRD + "/namespaces/gw/networksets/all", object("all", "gw", gateway, nets), true,
		},
		"without the label of Pods": {
			calicoCRD + "/namespaces/gw/networksets/all", object("all", "gw", fakecluster.Object{"app": "gateway"}, nets), true,
		},
		"a set elsewhere that claims the namespace": {
			calicoCRD + "/namespaces/other/networksets/all", object("all", "other", byLabel, nets), true,
		},
		"a global set that claims the namespace": {
			calicoCRD + "/globalnetworksets/all", object("all", "", byLabel, nets), true,
		},
		"a global set without a namespace": {
			calicoCRD + "/globalnetworksets/all", object("all", "", gateway, nets), false,
		},
		"a set elsewhere": {
			calicoCRD + "/namespaces/other/networksets/all", object("all", "other", gateway, nets), false,
		},
		"a host endpoint that claims the namespace": {
			calicoCRD + "/hostendpoints/all", object("all", "", byLabel, fakecluster.Object{"node": "n9", "expectedIPs": []any{"192.0.2.10"}}), true,
		},
		"a host endpoint without a namespace": {
			calicoCRD + "/hostendpoints/all", object("all", "", gateway, fakecluster.Object{"node": "n9", "expectedIPs": []any{"192.0.2.10"}}), false,
		},
		"a set with other labels": {
			calicoCRD + "/namespaces/gw/networksets/all", object("all", "gw", fakecluster.Object{"app": "web"}, nets), false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			in := e.running(t, launch("a"))
			e.c.Put(tt.path, tt.object)
			if tt.refused {
				broken(t, in)
				_, err := e.platform.Prepare(t.Context(), launch("b"))
				refused(t, err, isolation.NoNeighbours)
				return
			}
			select {
			case <-in.Broken():
				_, err := in.Wait(t.Context())
				t.Fatalf("broken: %v", err)
			case <-time.After(time.Second):
			}
		})
	}
}

// A set that matches the workload's labels reaches the gateway as the workload
// does.
func TestNetworkSetAsTheWorkload(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	instance := fakecluster.Labels(e.c.Get(e.pod(t)), "metadata", "labels")["go-x-workload/instance"]
	e.c.Put(calicoCRD+"/namespaces/work/networksets/x", object("x", "work",
		fakecluster.Object{"go-x-workload/instance": instance}, fakecluster.Object{"nets": []any{"192.0.2.0/24"}}))
	broken(t, in)
	if _, err := in.Wait(t.Context()); err == nil || !strings.Contains(err.Error(), "arrival_identity") {
		t.Errorf("Wait = %v", err)
	}
}

// Without the right to list what widens, the preflight refuses.
func TestPreflightNeedsTiersAndSets(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"/tiers", "/networksets", "/globalnetworksets", "/hostendpoints"} {
		t.Run(resource, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.c.Do(func(c *fakecluster.Cluster) {
				c.Deny = func(_, path string) (int, string) {
					if strings.HasPrefix(path, calicoCRD) && strings.HasSuffix(path, resource) {
						return http.StatusForbidden, "Forbidden"
					}
					return 0, ""
				}
			})
			c, err := e.platform.Capabilities(t.Context())
			if err != nil || c.Support != isolation.Incompatible {
				t.Errorf("Capabilities = %s %v, %v", c.Support, c.Notes, err)
			}
			_, err = e.platform.Prepare(t.Context(), launch("a"))
			refused(t, err, "")
		})
	}
}

// nativeCalico is a cluster whose Calico keeps everything in custom resources
// of projectcalico.org/v3 and serves no other group.
type nativeCalico struct{}

func (nativeCalico) RoundTrip(q *http.Request) (*http.Response, error) {
	q = q.Clone(q.Context())
	switch {
	case strings.HasPrefix(q.URL.Path, calicoCRD):
		q.URL.Path = "/nowhere/x"
	case strings.HasPrefix(q.URL.Path, "/apis/projectcalico.org/v3"):
		q.URL.Path = calicoCRD + strings.TrimPrefix(q.URL.Path, "/apis/projectcalico.org/v3")
	}
	return http.DefaultTransport.RoundTrip(q)
}

// There a name like that of a copy is a policy like any other.
func TestNativeCalicoResourcesHaveNoCopies(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"other", "knp.default.gox-default-deny"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			to := kubernetes.API{URL: e.c.URL(), Client: &http.Client{Transport: nativeCalico{}}}
			n, err := calico.New(to)
			if err != nil {
				t.Fatal(err)
			}
			in, err := platformAt(t, to, e.gw, n).Prepare(t.Context(), launch("a"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = in.Close(context.Background()) })
			if err := in.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			calicoPolicy(e.c, "work", name, "all()")
			broken(t, in)
		})
	}
}

// A migration can leave the group of the custom resources behind, served and
// without the policies: a name like that of a copy still says nothing.
type leftoverCRD struct{}

func (leftoverCRD) RoundTrip(q *http.Request) (*http.Response, error) {
	q = q.Clone(q.Context())
	p := q.URL.Path
	switch {
	case strings.HasPrefix(p, calicoCRD) && strings.HasSuffix(p, "/work/networkpolicies"):
		q.URL.Path = calicoCRD + "/namespaces/nowhere/networkpolicies"
	case strings.HasPrefix(p, "/apis/projectcalico.org/v3"):
		q.URL.Path = calicoCRD + strings.TrimPrefix(p, "/apis/projectcalico.org/v3")
	}
	return http.DefaultTransport.RoundTrip(q)
}

// apiServerCopies is a cluster with Calico's API server, which lists the
// policies in the namespace "copies" for those of the namespace "work".
type apiServerCopies struct{}

func (apiServerCopies) RoundTrip(q *http.Request) (*http.Response, error) {
	q = q.Clone(q.Context())
	switch p := q.URL.Path; {
	case p == "/apis/projectcalico.org/v3/namespaces/work/networkpolicies":
		q.URL.Path = calicoCRD + "/namespaces/copies/networkpolicies"
	case strings.HasPrefix(p, "/apis/projectcalico.org/v3"):
		q.URL.Path = "/nowhere/x"
	}
	return http.DefaultTransport.RoundTrip(q)
}

// A copy of a policy of Kubernetes is known by the UID that Calico derives from
// the original's, and only such a one is left out.
func TestCopiesOfPolicies(t *testing.T) {
	t.Parallel()
	// A UID and what Calico makes of it.
	const original, derived = "01020304-0506-4708-890a-0b0c0d0e0f10", "8040c020-a060-4710-8950-d030b070f008"
	for name, tt := range map[string]struct {
		transport http.RoundTripper
		namespace string
		uid       string
		refused   bool
	}{
		"a copy":                   {apiServerCopies{}, "copies", derived, false},
		"with another UID":         {apiServerCopies{}, "copies", "8040c020-a060-4710-8950-d030b070f009", true},
		"with the original's UID":  {apiServerCopies{}, "copies", original, true},
		"a left over custom group": {leftoverCRD{}, "work", "8040c020-a060-4710-8950-d030b070f009", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.c.Do(func(c *fakecluster.Cluster) {
				c.Mutate = func(path string, o fakecluster.Object) {
					if strings.HasPrefix(path, "/apis/networking.k8s.io/") {
						fakecluster.Map(o, "metadata")["uid"] = original
					}
				}
			})
			to := kubernetes.API{URL: e.c.URL(), Client: &http.Client{Transport: tt.transport}}
			n, err := calico.New(to)
			if err != nil {
				t.Fatal(err)
			}
			in, err := platformAt(t, to, e.gw, n).Prepare(t.Context(), launch("a"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = in.Close(context.Background()) })
			if err := in.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			pod := e.pod(t)
			copied := "knp.default." + pod[strings.LastIndexByte(pod, '/')+1:]
			e.c.Put(calicoCRD+"/namespaces/"+tt.namespace+"/networkpolicies/"+copied, fakecluster.Object{
				"metadata": fakecluster.Object{"name": copied, "namespace": "work", "uid": tt.uid},
				"spec":     fakecluster.Object{"selector": "all()", "egress": []any{fakecluster.Object{"action": "Allow"}}},
			})
			if tt.refused {
				broken(t, in)
				return
			}
			select {
			case <-in.Broken():
				_, err := in.Wait(t.Context())
				t.Fatalf("broken: %v", err)
			case <-time.After(2 * time.Second):
			}
		})
	}
}

// The policies judge the Pod by the service account "default".
func TestAnotherServiceAccount(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.c.Do(func(c *fakecluster.Cluster) {
		c.Mutate = func(path string, o fakecluster.Object) {
			if strings.Contains(path, "/work/pods/") {
				fakecluster.Map(o, "spec")["serviceAccountName"] = "other"
			}
		}
	})
	_, err := e.platform.Prepare(t.Context(), launch("a"))
	refused(t, err, isolation.FixedNetwork)
	if !strings.Contains(err.Error(), "serviceAccountName") {
		t.Errorf("Prepare = %v", err)
	}
}

// A zone or region of the Pod that is not the node's is a change of the Pod.
func TestZoneOfAnotherNode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.c.Do(func(c *fakecluster.Cluster) {
		c.Mutate = func(path string, o fakecluster.Object) {
			if strings.Contains(path, "/work/pods/") {
				fakecluster.Map(fakecluster.Map(o, "metadata"), "labels")["topology.kubernetes.io/zone"] = "elsewhere"
			}
		}
	})
	_, err := e.platform.Prepare(t.Context(), launch("a"))
	refused(t, err, isolation.FixedNetwork)
}

// The policy of a workload stays as long as its Pod does.
func TestPoliciesGoAfterThePods(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithCallTimeout(time.Second))
	in := e.running(t, launch("a"))
	e.c.Do(func(c *fakecluster.Cluster) { c.KeepPods = true })
	if err := in.Close(t.Context()); err == nil {
		t.Fatal("Close passed although the Pod stays")
	}
	name := e.name(launch("a"))
	if e.c.Get("/apis/networking.k8s.io/v1/namespaces/work/networkpolicies/"+name) == nil {
		t.Error("the policy is gone before the Pod")
	}
	e.c.Do(func(c *fakecluster.Cluster) { c.KeepPods = false })
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A workload's container that runs before it was let go breaks the workload.
func TestRunsBeforeItWasStarted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.prepare(t, launch("a"))
	e.c.Change(e.pod(t), func(o fakecluster.Object) {
		fakecluster.Map(o, "status")["containerStatuses"] = []any{
			fakecluster.Object{"name": "workload", "state": fakecluster.Object{"running": fakecluster.Object{}}},
		}
	})
	broken(t, in)
	if _, err := waitFor(t, in); err == nil || !strings.Contains(err.Error(), "not started") {
		t.Errorf("Wait = %v", err)
	}
}

// Removal takes the objects of one Prepare only.
func TestRemovalKeepsAnotherNonce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	name := e.name(launch("a"))
	own := e.c.Get("/api/v1/namespaces/work/configmaps/" + name)
	labels := fakecluster.Object{}
	for k, v := range fakecluster.Labels(own, "metadata", "labels") {
		labels[k] = v
	}
	labels["go-x-workload/nonce"], labels["go-x-workload/part"] = "another", "files"
	other := "/api/v1/namespaces/work/configmaps/" + name + "-f9"
	e.c.Put(other, fakecluster.Object{"metadata": fakecluster.Object{"name": name + "-f9", "namespace": "work", "labels": labels}})
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.c.Get(other) == nil {
		t.Error("the object of another Prepare is gone")
	}
}

// A kill that gets nowhere does not keep the gateway from being told.
func TestDetachBesideTheKill(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	pod := e.pod(t)
	restore := deny(e.c, http.StatusServiceUnavailable, http.MethodDelete, pod)
	defer restore()
	var detached atomic.Bool
	e.gw.failing("detach", func(context.Context) error { detached.Store(true); return nil })
	widen(e.c)
	broken(t, in)
	until := time.Now().Add(20 * time.Second)
	for !detached.Load() {
		if time.Now().After(until) {
			t.Fatal("Detach was not called")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := waitFor(t, in); !errors.Is(err, isolation.ErrStopUnconfirmed) {
		t.Errorf("Wait = %v", err)
	}
}
