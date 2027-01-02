package egress_test

import (
	"context"
	"fmt"
	"log"
	"net/http"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// pinnedPolicy tunnels one host. Its second rule reads the method before it
// tests the host.
const pinnedPolicy = `
apiVersion: policy/v1
id: pinned
rules:
  - id: lookup
    when: action == "dns.resolve" && destination.host == "pinned.example.com"
    result:
      effect: allow
  - id: tunnel
    when: action == "network.connect" && destination.host == "pinned.example.com"
    result:
      effect: allow
      obligations:
        - type: tls.mode
          parameters: {mode: passthrough}
  - id: upload
    when: action == "http.request" && request.method == "PUT" && destination.host == "api.example.com"
    result:
      effect: allow
`

func exampleExplainDecider() *egress.Decider {
	rules := load(func(ctx context.Context) (*egress.Rules, error) {
		p, err := policy.ParseYAML([]byte(pinnedPolicy))
		if err != nil {
			return nil, err
		}
		return egress.Compile(ctx, policy.Set{Layers: []policy.Layer{
			{Name: "project", Mode: policy.Grant, Policies: []policy.Policy{p}},
		}})
	})
	_, stop := exampleSources()
	d, err := egress.New(rules, stop)
	if err != nil {
		log.Fatal(err) //nolint:revive // an example helper
	}
	return d
}

// Why a tunnel is refused: the rule that stands against it, and whether the
// order of its conditions is the reason.
func ExampleDecider_ConnectOperation() {
	d := exampleExplainDecider()
	excepted, err := gateway.HostList("pinned.example.com:443")
	if err != nil {
		log.Fatal(err)
	}
	op, err := d.ConnectOperation(gateway.Identity{ID: "build-agent"}, "Pinned.Example.com:443", excepted)
	if err != nil {
		log.Fatal(err)
	}
	e, err := d.Explain(context.Background(), op)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(op.Host, op.WillInspect, e.Verdict.Code)
	b := e.Blocker
	fmt.Println(b.Layer, b.Policy, b.Rule, b.Failed, b.RuleOrder)
	// Output:
	// pinned.example.com false tunnel_refused
	// project pinned upload true true
}

// Ask about a request without building the Operation by hand.
func ExampleRequestOperation() {
	d := exampleExplainDecider()
	op, err := egress.RequestOperation(gateway.Identity{ID: "build-agent"}, http.MethodPut,
		"https://API.example.com/items?dry_run=1")
	if err != nil {
		log.Fatal(err)
	}
	e, err := d.Explain(context.Background(), op)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(op.Host, op.Port, op.Path, op.Query)
	fmt.Println(e.Verdict.Allow)
	// Output:
	// api.example.com 443 /items dry_run=1
	// true
}

// A lookup is explained like an operation.
func ExampleDecider_ExplainResolve() {
	d := exampleExplainDecider()
	for _, name := range []string{"pinned.example.com", "other.example.com"} {
		e, err := d.ExplainResolve(context.Background(), gateway.Identity{ID: "build-agent"}, name)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(name, e.Resolution.Allow)
		for _, r := range e.Rules() {
			fmt.Println(" ", r.Policy, r.Rule, r.Effect)
		}
	}
	// Output:
	// pinned.example.com true
	//   pinned lookup allow
	// other.example.com false
}
