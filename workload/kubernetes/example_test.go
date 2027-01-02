package kubernetes_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/calico"
)

// standIn answers as a cluster whose Calico was installed by its manifest and
// still accepts traffic from a Pod to its node, so that the examples run
// without a cluster.
func standIn() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := `{"items":[]}`
		switch {
		case r.URL.Path == "/version":
			answer = `{"gitVersion":"v1.36.4"}`
		case strings.HasSuffix(r.URL.Path, "/daemonsets/calico-node"):
			answer = `{"spec":{"template":{"spec":{"containers":[{"name":"calico-node",
				"env":[{"name":"FELIX_DEFAULTENDPOINTTOHOSTACTION","value":"ACCEPT"}]}]}}}}`
		case strings.HasSuffix(r.URL.Path, "/clusterinformations/default"):
			answer = `{"spec":{"calicoVersion":"v3.33.1"}}`
		}
		_, _ = io.WriteString(w, answer)
	}))
}

// myGateway is the application's side of its gateway.
type myGateway struct{}

func (myGateway) Attach(context.Context, kubernetes.Attachment) error { return nil }
func (myGateway) Admit(context.Context, kubernetes.Attachment) error  { return nil }
func (myGateway) Detach(context.Context, kubernetes.Attachment) error { return nil }

// newPlatform is what an application does once.
func newPlatform(url string) (*kubernetes.Platform, error) {
	// The client carries the TLS settings and the credentials of the account.
	api := kubernetes.API{URL: url}
	network, err := calico.New(api)
	if err != nil {
		return nil, err
	}
	return kubernetes.New(api,
		kubernetes.Gateway{
			Namespace: "gateways", Selector: map[string]string{"app": "gateway"},
			FirstPort: 31000, LastPort: 31999, ClosedPort: 9999,
			Controller: myGateway{},
		},
		kubernetes.Namespaces{Workload: "workloads", Control: "controls"},
		network,
		"registry.example.com/podgate:0.1.0",
		// Without this or WithHostControl, network.no_host holds only
		// partially and the default profile refuses.
		kubernetes.WithNodeCanary(5111),
	)
}

// Capabilities reads what the cluster and its network plugin can do. It
// creates nothing.
func Example() {
	cluster := standIn()
	defer cluster.Close()
	p, err := newPlatform(cluster.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	c, err := p.Capabilities(context.Background())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(c.Platform, c.Version, c.Support)
	fmt.Println("default drop to the node:", c.Features[kubernetes.FeatureHostDrop])
	// Output:
	// kubernetes v1.36.4 implemented_unverified
	// default drop to the node: false
}

// A cluster that does not isolate a Pod from its node is refused before
// anything is created, and the error says which guarantee is missing.
func ExamplePlatform_Validate() {
	cluster := standIn()
	defer cluster.Close()
	p, err := newPlatform(cluster.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = p.Validate(context.Background(), isolation.Profile{})
	if refused, ok := errors.AsType[*isolation.RefusedError](err); ok {
		for _, problem := range refused.Problems {
			if problem.Guarantee == isolation.NoHost {
				fmt.Println(problem.Guarantee)
			}
		}
	}
	// Output: network.no_host
}

// Sweep removes what earlier processes left, except what the application says
// still runs.
func ExamplePlatform_Sweep() {
	cluster := standIn()
	defer cluster.Close()
	p, err := newPlatform(cluster.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	removed, err := p.Sweep(context.Background(), func(id string, generation int64) bool {
		return id == "build-42" && generation == 3
	})
	fmt.Println(removed, err)
	// Output: 0 <nil>
}
