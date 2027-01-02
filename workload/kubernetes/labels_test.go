package kubernetes_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

const zoneLabel = "topology.kubernetes.io/zone"

// zoned gives the nodes of the cluster a zone and a region, which Kubernetes
// then copies to the Pods that it schedules.
func zoned(c *fakecluster.Cluster) {
	for _, n := range []string{"n1", "n2"} {
		c.Change("/api/v1/nodes/"+n, func(o fakecluster.Object) {
			labels := fakecluster.Map(fakecluster.Map(o, "metadata"), "labels")
			labels[zoneLabel], labels["topology.kubernetes.io/region"] = "zone-a", "region-a"
		})
	}
	c.Do(func(c *fakecluster.Cluster) { c.TopologyLabels = true })
}

// The zone and region that Kubernetes copies from the node to the Pod do not
// count as a change of the Pod.
func TestTopologyLabels(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	zoned(e.c)
	in := e.running(t, launch("a"))
	if got := fakecluster.Labels(e.c.Get(e.pod(t)), "metadata", "labels")[zoneLabel]; got != "zone-a" {
		t.Fatalf("the Pod has no zone: %q", got)
	}
	select {
	case <-in.Broken():
		_, err := waitFor(t, in)
		t.Fatalf("broke: %v", err)
	case <-time.After(time.Second):
	}
}

// Nothing else that is added to the Pod passes, and neither does a zone that is
// not the one of the node.
func TestOtherAddedLabelsAreRefused(t *testing.T) {
	t.Parallel()
	for name, l := range map[string][2]string{
		"another zone": {zoneLabel, "zone-b"},
		"another key":  {"topology.kubernetes.io/rack", "r1"},
		"any label":    {"team", "a"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			zoned(e.c)
			in := e.running(t, launch("a"))
			e.c.Change(e.pod(t), func(o fakecluster.Object) {
				fakecluster.Map(fakecluster.Map(o, "metadata"), "labels")[l[0]] = l[1]
			})
			broken(t, in)
		})
	}
}

// A policy that selects by the zone of the node widens, and is found.
func TestPolicyByZoneWidens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	zoned(e.c)
	e.c.Put("/apis/crd.projectcalico.org/v1/globalnetworkpolicies/zonal", fakecluster.Object{
		"metadata": fakecluster.Object{"name": "zonal"},
		"spec": fakecluster.Object{
			"selector": zoneLabel + " == 'zone-a'", "egress": []any{fakecluster.Object{"action": "Allow"}},
		},
	})
	if _, err := e.platform.Prepare(t.Context(), launch("a")); !errors.Is(err, isolation.ErrRefused) {
		t.Fatalf("Prepare = %v", err)
	}
}
