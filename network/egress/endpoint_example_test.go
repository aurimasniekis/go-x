package egress_test

import (
	"context"
	"fmt"
	"log"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/live"
)

// endpointPolicy allows one endpoint, with what goes with its requests.
const endpointPolicy = `
apiVersion: policy/v1
id: models
rules:
  - id: complete
    when: action == "http.request" && endpoint == "models" && request.method == "POST"
    result:
      effect: allow
      obligations:
        - type: credential.use
          parameters: {reference: models/key}
        - type: headers.request
          parameters:
            set: {X-Team: build}
            remove: [X-Debug]
        - type: headers.response
          parameters: {remove: [Server]}
        - type: limit.response
          parameters: {max: 1048576}
`

func exampleEndpointDecider() *egress.Decider {
	rules := load(func(ctx context.Context) (*egress.Rules, error) {
		p, err := policy.ParseYAML([]byte(endpointPolicy))
		if err != nil {
			return nil, err
		}
		return egress.Compile(ctx, policy.Set{Layers: []policy.Layer{
			{Name: "project", Mode: policy.Grant, Policies: []policy.Policy{p}},
		}})
	})
	_, stop := exampleSources()
	d, err := egress.New(egress.Aged(rules, live.DefaultMaxAge), egress.Aged(stop, live.DefaultMaxAge))
	if err != nil {
		log.Fatal(err) //nolint:revive // an example helper
	}
	return d
}

// endpointRequest is what a gateway passes for a request to an endpoint.
func endpointRequest(name string) gateway.Operation {
	op := request("POST", "/v1/complete")
	op.Entry, op.Endpoint = gateway.EntryEndpoint, name
	return op
}

// A rule judges a service endpoint by its name and says what happens to the
// headers and how long the response may be. Header values are policy, never
// secrets: the key is attached by the gateway's credentials.
func ExampleDecider_Decide_endpoint() {
	d := exampleEndpointDecider()
	for _, name := range []string{"models", "other"} {
		v, err := d.Decide(context.Background(), endpointRequest(name), true)
		if err != nil {
			log.Fatal(err)
		}
		if !v.Allow {
			fmt.Println(name, v.Code)
			continue
		}
		fmt.Println(name, v.Credential, v.RequestHeaders.Set, v.RequestHeaders.Remove, v.ResponseHeaders.Remove, v.MaxResponse)
	}
	// Output:
	// models models/key map[X-Team:build] [X-Debug] [Server] 1048576
	// other denied
}

// Explain answers as Decide would, without side effects, and names the rules.
func ExampleDecider_Explain() {
	d := exampleEndpointDecider()
	e, err := d.Explain(context.Background(), endpointRequest("models"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Verdict.Allow)
	for _, r := range e.Rules() {
		fmt.Println(r.Document, r.Layer, r.Policy, r.Rule, r.Effect)
	}
	// Output:
	// true
	// rules project models complete allow
}

// The gateway needs the tunnel exceptions of the settings the rules are made
// from: write them once.
func ExampleTunnelExceptions() {
	organization := egress.InspectionSettings{
		Mode:       egress.InspectionRequired,
		Exceptions: []egress.Exception{{Host: "pinned.example.com", Port: 443}},
	}
	excepted, err := egress.TunnelExceptions(organization)
	if err != nil {
		log.Fatal(err)
	}
	// For gateway.WithTunnelExceptions.
	for _, host := range []string{"pinned.example.com", "api.example.com"} {
		fmt.Println(host, excepted(gateway.Operation{Host: host, Port: 443}))
	}
	// Output:
	// pinned.example.com true
	// api.example.com false
}
