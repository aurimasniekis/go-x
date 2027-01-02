package egress_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	approval "github.com/aurimasniekis/go-x/approval/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/live"
)

// exampleRules allows reads with a credential and lets writes wait for a
// maintainer.
const exampleRules = `
apiVersion: policy/v1
id: api
rules:
  - id: read
    when: action == "http.request" && destination.host == "api.example.com" && request.method == "GET"
    result:
      effect: allow
      obligations:
        - type: credential.use
          parameters: {reference: api/readonly}
  - id: write
    when: action == "http.request" && destination.host == "api.example.com" && request.method == "POST"
    result:
      effect: require_approval
      obligations:
        - type: approval.require
          parameters: {approvers: maintainers, valid_for: 10m}
`

// load makes a live value of rules. A real loader reads them from a store and
// returns live.ErrUnchanged while they have not changed.
func load(compile func(context.Context) (*egress.Rules, error)) *live.Value[*egress.Rules] {
	v, err := live.New(func(ctx context.Context, have uint64) (live.Snapshot[*egress.Rules], error) {
		if have == 1 {
			return live.Snapshot[*egress.Rules]{}, live.ErrUnchanged
		}
		rules, err := compile(ctx)
		if err != nil {
			return live.Snapshot[*egress.Rules]{}, err
		}
		return live.Snapshot[*egress.Rules]{Value: rules, Revision: rules.Revision(), Sequence: 1}, nil
	})
	if err != nil {
		log.Fatal(err) //nolint:revive // an example helper
	}
	// A service runs v.Run instead, which keeps the value fresh.
	if _, err := v.GetFresh(context.Background(), 0); err != nil {
		log.Fatal(err) //nolint:revive // an example helper
	}
	return v
}

func exampleSources() (rules, stop *live.Value[*egress.Rules]) {
	rules = load(func(ctx context.Context) (*egress.Rules, error) {
		p, err := policy.ParseYAML([]byte(exampleRules))
		if err != nil {
			return nil, err
		}
		return egress.Compile(ctx, policy.Set{Layers: []policy.Layer{
			{Name: "project", Mode: policy.Grant, Policies: []policy.Policy{p}},
		}})
	})
	stop = load(func(ctx context.Context) (*egress.Rules, error) {
		return egress.CompileEmergency(ctx, nil) // empty, and it has to exist
	})
	return rules, stop
}

// request is what a gateway passes for an inspected request.
func request(method, path string) gateway.Operation {
	return gateway.Operation{
		Identity: gateway.Identity{ID: "build-agent"}, Protocol: gateway.ProtocolHTTP, Entry: gateway.EntryProxy,
		Host: "api.example.com", Port: 443, Scheme: "https", Method: method, Path: path,
		Inspected: true, FlowID: "flw_" + method + path,
		BodyDigest: func(context.Context, int64) ([32]byte, error) { return [32]byte{}, nil },
	}
}

// A Decider for a gateway: give it to gateway.WithDecider, with a
// credential.Broker for gateway.WithCredentials.
func Example() {
	ctx := context.Background()
	rules, stop := exampleSources()
	// load makes values of the default maximum age. Saying so lets open flows
	// be decided again when the rules would go stale, not every second.
	d, err := egress.New(egress.Aged(rules, live.DefaultMaxAge), egress.Aged(stop, live.DefaultMaxAge))
	if err != nil {
		log.Fatal(err)
	}
	g, err := gateway.New(gateway.WithDecider(d))
	if err != nil {
		log.Fatal(err)
	}
	// Open flows are decided again when the rules change.
	defer rules.OnChange(func(live.Snapshot[*egress.Rules]) { g.Invalidate() })()
	defer stop.OnChange(func(live.Snapshot[*egress.Rules]) { g.Invalidate() })()

	for _, method := range []string{"GET", "DELETE"} {
		v, err := d.Decide(ctx, request(method, "/items"), true)
		if err != nil {
			log.Print(err)
			return
		}
		fmt.Println(method, v.Allow, v.Code, v.Credential)
	}
	// Output:
	// GET true  api/readonly
	// DELETE false denied
}

// A write waits for a person, and the approval runs it once.
func ExampleDecider_Decide_approval() {
	ctx := context.Background()
	rules, stop := exampleSources()
	approvals, err := approval.New(approval.NewMemoryStore(),
		func(_ context.Context, actor, group string, _ approval.Operation) (bool, error) {
			return actor == "maria" && group == "maintainers", nil
		})
	if err != nil {
		log.Fatal(err)
	}
	d, err := egress.New(rules, stop, egress.WithApprovals(approvals))
	if err != nil {
		log.Fatal(err)
	}

	op := request("POST", "/items")
	v, err := d.Decide(ctx, op, true)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(v.Allow, v.Code)

	id := v.Details[egress.DetailApprovalID]
	if _, err := approvals.Decide(ctx, id, approval.Vote{Actor: "maria", Approve: true}); err != nil {
		log.Fatal(err)
	}
	// The client retries.
	v, err = d.Decide(ctx, op, true)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(v.Allow, v.AuditRequired)
	// Output:
	// false approval_required
	// true true
}

// A level above demands inspection; a level below cannot turn it off.
func ExampleInspectionPolicy() {
	ctx := context.Background()
	organization, err := egress.InspectionPolicy("organization", egress.InspectionSettings{
		Mode:       egress.InspectionRequired,
		Exceptions: []egress.Exception{{Host: "pinned.example.com", Port: 443}},
	})
	if err != nil {
		log.Fatal(err)
	}
	project, err := egress.InspectionPolicy("project", egress.InspectionSettings{Mode: egress.InspectionDisabled})
	if err != nil {
		log.Fatal(err)
	}
	rules, err := egress.Compile(ctx, policy.Set{Layers: []policy.Layer{
		{Name: "access", Mode: policy.Grant, Policies: []policy.Policy{{ID: "all", Rules: []policy.Rule{
			{ID: "all", Result: policy.RuleResult{Effect: policy.EffectAllow}},
		}}}},
		{Name: "organization", Mode: policy.Guard, Policies: []policy.Policy{organization}},
		{Name: "project", Mode: policy.Guard, Policies: []policy.Policy{project}},
	}})
	if err != nil {
		log.Fatal(err)
	}
	stop := load(func(ctx context.Context) (*egress.Rules, error) { return egress.CompileEmergency(ctx, nil) })
	d, err := egress.New(load(func(context.Context) (*egress.Rules, error) { return rules, nil }), stop)
	if err != nil {
		log.Fatal(err)
	}
	for _, host := range []string{"pinned.example.com", "api.example.com"} {
		v, err := d.Decide(ctx, gateway.Operation{
			Identity: gateway.Identity{ID: "build-agent"}, Protocol: gateway.ProtocolConnect, Entry: gateway.EntryProxy,
			Host: host, Port: 443,
		}, true)
		fmt.Println(host, v.Passthrough, errors.Is(err, egress.ErrIndeterminate))
	}
	// Output:
	// pinned.example.com true false
	// api.example.com false true
}

// The emergency document stops a destination whatever the rules allow.
func ExampleCompileEmergency() {
	ctx := context.Background()
	rules, _ := exampleSources()
	stop := load(func(ctx context.Context) (*egress.Rules, error) {
		return egress.CompileEmergency(ctx, []policy.Policy{{ID: "incident", Rules: []policy.Rule{{
			ID: "stop", When: `destination.host == "api.example.com"`,
			Result: policy.RuleResult{Effect: policy.EffectDeny, Reason: "stopped during an incident"},
		}}}})
	})
	d, err := egress.New(rules, stop)
	if err != nil {
		log.Fatal(err)
	}
	v, err := d.Decide(ctx, request("GET", "/items"), true)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(v.Allow, v.Reason)
	// Output: false stopped during an incident
}

// A DNS server in front of the gateway answers only for allowed names.
func ExampleDecider_Resolve() {
	ctx := context.Background()
	rules := load(func(ctx context.Context) (*egress.Rules, error) {
		return egress.Compile(ctx, policy.Set{Layers: []policy.Layer{
			{Name: "names", Mode: policy.Grant, Policies: []policy.Policy{{ID: "dns", Rules: []policy.Rule{{
				ID: "api", When: `action == "dns.resolve" && hostMatches("*.example.com", destination.host)`,
				Result: policy.RuleResult{Effect: policy.EffectAllow},
			}}}}},
		}})
	})
	_, stop := exampleSources()
	d, err := egress.New(rules, stop)
	if err != nil {
		log.Fatal(err)
	}
	for _, name := range []string{"api.example.com.", "elsewhere.test"} {
		r, err := d.Resolve(ctx, gateway.Identity{ID: "build-agent"}, name)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(name, r.Allow)
	}
	// Output:
	// api.example.com. true
	// elsewhere.test false
}
