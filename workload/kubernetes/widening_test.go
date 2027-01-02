package kubernetes_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

// calicoPolicy stores a policy of Calico that allows every destination.
func calicoPolicy(c *fakecluster.Cluster, namespace, name, selector string) {
	path := "/apis/crd.projectcalico.org/v1/globalnetworkpolicies/"
	if namespace != "" {
		path = "/apis/crd.projectcalico.org/v1/namespaces/" + namespace + "/networkpolicies/"
	}
	c.Put(path+name, fakecluster.Object{"metadata": fakecluster.Object{"name": name}, "spec": fakecluster.Object{
		"selector": selector, "egress": []any{fakecluster.Object{"action": "Allow"}},
	}})
}

// Whatever may select the Pod and cannot be shown not to, widens.
func TestWideningIsNotMissed(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]struct{ namespace, name, selector string }{
		"the namespace name that Calico adds": {"", "x", "pcns.projectcalico.org/name == 'work'"},
		"the namespace label of Kubernetes":   {"", "x", "pcns.kubernetes.io/metadata.name == 'work'"},
		"a label of Calico that is not known": {"", "x", "projectcalico.org/something == 'a'"},
		"its absence":                         {"", "x", "!has(projectcalico.org/something)"},
		"one of the namespace":                {"", "x", "pcns.projectcalico.org/other != 'a'"},
		"a selector that cannot be read":      {"", "x", "app === 'a'"},
		"the name of Calico's copies":         {"work", "knp.default.x", "all()"},
		"the name of a copy of a policy":      {"work", "knp.default.gox-default-deny", "all()"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			calicoPolicy(e.c, p.namespace, p.name, p.selector)
			in, err := e.platform.Prepare(t.Context(), launch("a"))
			if !errors.Is(err, isolation.ErrRefused) {
				if in != nil {
					_ = in.Close(t.Context())
				}
				t.Fatalf("Prepare = %v", err)
			}
		})
	}
}

// What is known not to select the Pod is not in the way.
func TestPoliciesOfOthersAreHarmless(t *testing.T) {
	t.Parallel()
	for name, selector := range map[string]string{
		"another namespace name": "pcns.projectcalico.org/name == 'other'",
		"another namespace":      "projectcalico.org/namespace == 'other'",
		"an absent label":        "has(app.example.com/x)",
		"nothing":                "global()",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			calicoPolicy(e.c, "", "x", selector)
			e.prepare(t, launch("a"))
		})
	}
}

const adminPolicies = "/apis/policy.networking.k8s.io/v1alpha1/adminnetworkpolicies/"

// A cluster-wide policy that allows something widens, and a version of their
// API that is not known says nothing about what it allows.
func TestClusterPolicies(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		versions []string
		action   string
		refused  bool
	}{
		"allows":             {[]string{"v1alpha1"}, "Allow", true},
		"passes":             {[]string{"v1alpha1"}, "Pass", true},
		"only denies":        {[]string{"v1alpha1", "v1alpha2"}, "Deny", false},
		"an unknown version": {[]string{"v1alpha1", "v1beta1"}, "Deny", true},
		// Marked by the fake: it serves one more resource than is known.
		"an unknown resource": {[]string{"v1alpha1"}, "Deny", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.c.Do(func(c *fakecluster.Cluster) {
				c.AdminVersions = tt.versions
				if name == "an unknown resource" {
					c.AdminResources = []string{"tierednetworkpolicies"}
				}
			})
			e.c.Put(adminPolicies+"x", fakecluster.Object{
				"metadata": fakecluster.Object{"name": "x"},
				"spec":     fakecluster.Object{"egress": []any{fakecluster.Object{"action": tt.action}}},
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
