package kubernetes_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

const policyPath = "/apis/networking.k8s.io/v1/namespaces/work/networkpolicies/"

// widen is a global policy of Calico that lets every Pod reach everything.
func widen(c *fakecluster.Cluster) {
	c.Put("/apis/crd.projectcalico.org/v1/globalnetworkpolicies/open", fakecluster.Object{
		"metadata": fakecluster.Object{"name": "open"},
		"spec":     fakecluster.Object{"selector": "all()", "egress": []any{fakecluster.Object{"action": "Allow"}}},
	})
}

func unwiden(c *fakecluster.Cluster) {
	c.Remove("/apis/crd.projectcalico.org/v1/globalnetworkpolicies/open")
}

func deny(c *fakecluster.Cluster, status int, method, part string) (restore func()) {
	c.Do(func(c *fakecluster.Cluster) {
		c.Deny = func(m, path string) (int, string) {
			if m == method && strings.Contains(path, part) {
				return status, http.StatusText(status)
			}
			return 0, ""
		}
	})
	return func() { c.Do(func(c *fakecluster.Cluster) { c.Deny = nil }) }
}

func offline(c *fakecluster.Cluster, is bool) { c.Do(func(c *fakecluster.Cluster) { c.Offline = is }) }

func (e *env) objects() []isolationtest.Object {
	var out []isolationtest.Object
	ids := map[string]string{}
	var labels []map[string]string
	paths := e.leftovers()
	for _, path := range paths {
		o := e.c.Get(path)
		l := fakecluster.Labels(o, "metadata", "labels")
		labels = append(labels, l)
		if id := fakecluster.Labels(o, "metadata", "annotations")["go-x-workload/id"]; id != "" {
			ids[l["go-x-workload/instance"]] = id
		}
	}
	for i, path := range paths {
		n, _ := strconv.ParseInt(labels[i]["go-x-workload/generation"], 10, 64)
		out = append(out, isolationtest.Object{Name: path, ID: ids[labels[i]["go-x-workload/instance"]], Generation: n})
	}
	return out
}

func (e *env) visible(id string, generation int64) ([]string, error) {
	name := kubernetes.NameOf("gox", id, generation)
	var out []string
	for _, path := range e.c.Paths("/work/") {
		if strings.Contains(path, name) {
			data, err := json.Marshal(e.c.Get(path))
			if err != nil {
				return nil, err
			}
			out = append(out, string(data))
		}
	}
	return out, nil
}

func TestConformance(t *testing.T) {
	t.Parallel()
	isolationtest.Run(t, func(t *testing.T) isolationtest.Fixture {
		t.Helper()
		images := kubernetes.WithImageInfo(func(_ context.Context, image string) (kubernetes.ImageInfo, error) {
			arch := "amd64"
			if strings.HasSuffix(image, ":arm64") {
				arch = "arm64"
			}
			return kubernetes.ImageInfo{Target: isolation.Target{OS: "linux", Arch: arch}}, nil
		})
		e := newEnv(t, images)
		name := func(l isolation.Launch) string { return kubernetes.NameOf("gox", l.ID, l.Generation) }
		refusing := func(what, method, part string) isolationtest.Failure {
			op := isolationtest.OpPrepare
			return isolationtest.Failure{Name: what, Operation: op, Inject: func() func() {
				return deny(e.c, http.StatusInternalServerError, method, part)
			}}
		}
		return isolationtest.Fixture{
			// A node has a route to its Pods.
			HostRoutesBack: true,
			Platform:       e.platform,
			Launch:         launch("conform"),
			Objects:        func(context.Context) ([]isolationtest.Object, error) { return e.objects(), nil },
			Workload: func(_ context.Context, id string, generation int64) (isolationtest.State, error) {
				n := kubernetes.NameOf("gox", id, generation)
				s := isolationtest.State{Started: e.c.Started(n)}
				if o := e.c.Get("/api/v1/namespaces/work/pods/" + n); o != nil {
					data, err := json.Marshal(o)
					if err != nil {
						return s, fmt.Errorf("pod: %w", err)
					}
					s.Running = strings.Contains(string(data), `{"name":"workload","state":{"running":{}}}`)
				}
				return s, nil
			},
			Failures: []isolationtest.Failure{
				refusing("no service", http.MethodPost, "/services"),
				refusing("no policy", http.MethodPost, "/networkpolicies"),
				refusing("no pod", http.MethodPost, "/pods"),
				refusing("no nodes", "LIST", "/nodes"),
				{Name: "gateway does not attach", Operation: isolationtest.OpPrepare, Inject: func() func() {
					e.gw.failing("attach", func(context.Context) error { return errors.New("no") })
					return func() { e.gw.failing("attach", nil) }
				}},
				{Name: "gateway does not admit", Operation: isolationtest.OpPrepare, Inject: func() func() {
					e.gw.failing("admit", func(context.Context) error { panic("admit") })
					return func() { e.gw.failing("admit", nil) }
				}},
				{Name: "policies may not be listed", Operation: isolationtest.OpValidate, Inject: func() func() {
					return deny(e.c, http.StatusForbidden, "LIST", "globalnetworkpolicies")
				}},
				{Name: "release not written", Operation: isolationtest.OpStart, Inject: func() func() {
					return deny(e.c, http.StatusInternalServerError, http.MethodPatch, "/pods/")
				}},
			},
			// Each touches its own workload only: the suite does not undo them.
			Changes: []isolationtest.Change{
				{Name: "a global policy widens", Apply: func(_ context.Context, l isolation.Launch) error {
					e.c.Put("/apis/crd.projectcalico.org/v1/globalnetworkpolicies/one", fakecluster.Object{
						"metadata": fakecluster.Object{"name": "one"},
						"spec": fakecluster.Object{
							"selector": "go-x-workload/instance == '" + name(l) + "'",
							"egress":   []any{fakecluster.Object{"action": "Allow"}},
						},
					})
					return nil
				}},
				{Name: "the policy is gone", Apply: func(_ context.Context, l isolation.Launch) error {
					e.c.Remove("/apis/crd.projectcalico.org/v1/globalnetworkpolicies/one")
					e.c.Remove(policyPath + name(l))
					return nil
				}},
				{Name: "the Pod gets another label", Apply: func(_ context.Context, l isolation.Launch) error {
					e.c.Change("/api/v1/namespaces/work/pods/"+name(l), func(o fakecluster.Object) {
						fakecluster.Map(fakecluster.Map(o, "metadata"), "labels")["role"] = "admin"
					})
					return nil
				}},
			},
			Breaks: []isolationtest.Change{
				{Name: "the policy is removed", Apply: func(_ context.Context, l isolation.Launch) error {
					e.c.Remove(policyPath + name(l))
					return nil
				}},
				{Name: "a global policy widens", Apply: func(context.Context, isolation.Launch) error {
					widen(e.c)
					return nil
				}, Restore: func(context.Context, isolation.Launch) error { unwiden(e.c); return nil }},
				{Name: "the API server is gone", Unreachable: true, Apply: func(context.Context, isolation.Launch) error {
					offline(e.c, true)
					return nil
				}, Restore: func(context.Context, isolation.Launch) error { offline(e.c, false); return nil }},
			},
			Restart: func() isolation.Platform {
				return platformOn(t, e.c, e.gw, newNetwork(t, e.c), images)
			},
			Foreign: &isolationtest.Foreign{Image: "example.com/app:arm64", Target: isolation.Target{OS: "linux", Arch: "arm64"}},
			Visible: func(_ context.Context, id string, generation int64) ([]string, error) {
				return e.visible(id, generation)
			},
			Timeout: 20 * time.Second,
		}
	})
}
