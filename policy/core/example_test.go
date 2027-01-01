package policy_test

import (
	"context"
	"errors"
	"fmt"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/policy/core"
)

// Authorization: a YAML policy grants, a guard limits, and the enforcer asks
// Permit, naming the obligations it can carry out.
func Example() {
	const repository = `
apiVersion: policy/v1
id: repository-access
default: {effect: deny, reason: No rule allows this}
rules:
  - id: read-own-project
    when: request.action == "read" and resource.project == subject.project
    result:
      effect: allow
      obligations:
        - type: credential.use
          parameters: {reference: source-host/readonly}
`
	type Input struct {
		Subject struct {
			Project string `json:"project"`
		} `json:"subject"` // vouched for by the application
		Resource struct {
			Project  string `json:"project"`
			Archived bool   `json:"archived"`
		} `json:"resource"`
		Request struct {
			Action string `json:"action"`
		} `json:"request"` // what the caller sent
	}

	engine, err := policy.New(policy.WithObligationType("credential.use", &policy.Schema{
		Type:   policy.TypeObject,
		Fields: map[string]*policy.Schema{"reference": {Type: policy.TypeString, Required: true}},
	}, policy.Repeat))
	if err != nil {
		panic(err)
	}
	schema, err := policy.SchemaOf[Input]()
	if err != nil {
		panic(err)
	}
	access, err := policy.ParseYAML([]byte(repository))
	if err != nil {
		panic(err)
	}
	frozen := policy.Policy{ID: "frozen", Rules: []policy.Rule{{
		ID: "archived", When: "resource.archived",
		Result: policy.RuleResult{Effect: policy.EffectDeny, Reason: "Repository is archived"},
	}}}
	program, err := engine.Compile(context.Background(), policy.Set{Layers: []policy.Layer{
		{Name: "organization", Mode: policy.Guard, Policies: []policy.Policy{frozen}},
		{Name: "project", Mode: policy.Grant, Policies: []policy.Policy{access}},
	}}, schema)
	if err != nil {
		panic(err)
	}

	var in Input
	in.Subject.Project, in.Resource.Project, in.Request.Action = "web", "web", "read"
	for range 2 {
		decision, err := program.Evaluate(context.Background(), in)
		if err != nil {
			panic(err) // the decision permits nothing
		}
		fmt.Printf("%s by rule %s\n", decision.Effect, decision.Reasons[0].Rule)
		if err := decision.Permit("credential.use"); errors.Is(err, policy.ErrDenied) {
			fmt.Println("refused")
		} else if err == nil {
			fmt.Println("use", decision.Obligations[0].Parameters["reference"])
		}
		in.Resource.Archived = true
	}
	// Output:
	// allow by rule read-own-project
	// use source-host/readonly
	// deny by rule archived
	// refused
}

// Placement: typed results carry application data, computed from the input.
func Example_placement() {
	engine, err := policy.New(policy.WithResultType("schedule", &policy.Schema{
		Type: policy.TypeObject,
		Fields: map[string]*policy.Schema{
			"pool":      {Type: policy.TypeString, Required: true},
			"max_hours": {Type: policy.TypeInt, Required: true},
		},
	}))
	if err != nil {
		panic(err)
	}
	type Input struct {
		Workload struct {
			GPU   bool `json:"requires_gpu"`
			Hours int  `json:"hours"`
		} `json:"workload"`
	}
	schema, err := policy.SchemaOf[Input]()
	if err != nil {
		panic(err)
	}
	placement, err := policy.ParseYAML([]byte(`
apiVersion: policy/v1
id: placement
strategy: first_applicable
rules:
  - id: gpu
    when: workload.requires_gpu
    result:
      type: schedule
      parameters: {pool: gpu}
      compute: {max_hours: "workload.hours * 2"}
default:
  type: schedule
  parameters: {pool: general, max_hours: 8}
`))
	if err != nil {
		panic(err)
	}
	program, err := engine.Compile(context.Background(), policy.Set{Layers: []policy.Layer{
		{Name: "base", Mode: policy.Grant, Policies: []policy.Policy{placement}},
	}}, schema)
	if err != nil {
		panic(err)
	}
	var in Input
	in.Workload.Hours = 3
	for _, gpu := range []bool{true, false} {
		in.Workload.GPU = gpu
		decision, err := program.Evaluate(context.Background(), in)
		if err != nil {
			panic(err)
		}
		r := decision.Results[0]
		fmt.Println(r.Type, r.Parameters["pool"], r.Parameters["max_hours"])
	}
	// Output:
	// schedule gpu 6
	// schedule general 8
}

// Event routing: collect every matching destination.
func Example_eventRouting() {
	engine, err := policy.New(policy.WithResultType("notify", &policy.Schema{
		Type:   policy.TypeObject,
		Fields: map[string]*policy.Schema{"channel": {Type: policy.TypeString, Required: true}},
	}))
	if err != nil {
		panic(err)
	}
	notify := func(id, when, channel string) policy.Rule {
		return policy.Rule{ID: id, When: when, Result: policy.RuleResult{
			Type: "notify", Parameters: map[string]any{"channel": channel},
		}}
	}
	routing := policy.Policy{ID: "routing", Strategy: policy.CollectAll, Rules: []policy.Rule{
		notify("all", "", "log"),
		notify("failures", `event.status == "failed"`, "oncall"),
		notify("releases", `event.kind == "release"`, "announcements"),
	}}
	schema, err := policy.ParseSchema([]byte(`{"type":"object","fields":{"event":{"type":"object","required":true,
  "fields":{"kind":{"type":"string","required":true},"status":{"type":"string","required":true}}}}}`))
	if err != nil {
		panic(err)
	}
	program, err := engine.Compile(context.Background(), policy.Set{Layers: []policy.Layer{
		{Name: "base", Mode: policy.Grant, Policies: []policy.Policy{routing}},
	}}, schema)
	if err != nil {
		panic(err)
	}
	decision, err := program.Evaluate(context.Background(), map[string]any{
		"event": map[string]any{"kind": "deploy", "status": "failed"},
	})
	if err != nil {
		panic(err)
	}
	for _, r := range decision.Results {
		fmt.Println(r.Parameters["channel"])
	}
	// Output:
	// log
	// oncall
}

// Explain says how a decision was reached and keeps sensitive values out.
func ExampleProgram_Explain() {
	engine, err := policy.New()
	if err != nil {
		panic(err)
	}
	type Input struct {
		User  string `json:"user"`
		Token string `json:"token" policy:"sensitive"`
	}
	schema, err := policy.SchemaOf[Input]()
	if err != nil {
		panic(err)
	}
	program, err := engine.Compile(context.Background(), policy.Set{Layers: []policy.Layer{{
		Name: "base", Mode: policy.Grant, Policies: []policy.Policy{{ID: "p", Rules: []policy.Rule{{
			ID: "known", When: `user == "alice" and token != ""`,
			Result: policy.RuleResult{Effect: policy.EffectAllow},
		}}}},
	}}}, schema)
	if err != nil {
		panic(err)
	}
	_, trace, err := program.Explain(context.Background(), Input{User: "alice", Token: "s3cr3t"})
	if err != nil {
		panic(err)
	}
	fmt.Print(trace.Text())
	// Output:
	// effect: allow
	// layer base (grant): allow
	//   policy p: allow
	//     known: matched
	//       token = [redacted]
	//       user = alice
}

// A policy may declare constants that the application overrides.
func ExampleWithParams() {
	engine, err := policy.New()
	if err != nil {
		panic(err)
	}
	limit := policy.Policy{ID: "limit", Params: map[string]any{"max": 10}, Rules: []policy.Rule{{
		ID: "small", When: "request.size <= params.max", Result: policy.RuleResult{Effect: policy.EffectAllow},
	}}}
	program, err := engine.Compile(context.Background(), policy.Set{Layers: []policy.Layer{
		{Name: "base", Mode: policy.Grant, Policies: []policy.Policy{limit}},
	}}, policy.Dynamic(), policy.WithParams("limit", map[string]any{"max": 100}))
	if err != nil {
		panic(err)
	}
	decision, err := program.Evaluate(context.Background(), map[string]any{"request": map[string]any{"size": 50}})
	fmt.Println(decision.Effect, err)
	// Output: allow <nil>
}

// ParseFS loads every policy of a directory, for example an embed.FS.
func ExampleParseFS() {
	files := fstest.MapFS{
		"policies/a.yaml": {Data: []byte("apiVersion: policy/v1\nid: a\n")},
		"policies/b.json": {Data: []byte(`{"apiVersion": "policy/v1", "id": "b"}`)},
	}
	policies, err := policy.ParseFS(files, "policies/*")
	if err != nil {
		panic(err)
	}
	for i := range policies {
		fmt.Println(policies[i].ID)
	}
	// Output:
	// a
	// b
}

// Functions extend the language with deterministic, bounded Go code.
func ExampleWithFunction() {
	engine, err := policy.New(
		policy.WithStandardFunctions(policy.FuncHostMatches),
		policy.WithFunction("internal", func(team string) bool { return team == "core" }, "reports internal teams"),
	)
	if err != nil {
		panic(err)
	}
	program, err := engine.Compile(context.Background(), policy.Set{Layers: []policy.Layer{{
		Name: "base", Mode: policy.Grant, Policies: []policy.Policy{{ID: "p", Rules: []policy.Rule{{
			ID: "r", When: `internal(subject.team) and hostMatches("*.example.com", request.host)`,
			Result: policy.RuleResult{Effect: policy.EffectAllow},
		}}}},
	}}}, policy.Dynamic())
	if err != nil {
		panic(err)
	}
	decision, err := program.Evaluate(context.Background(), map[string]any{
		"subject": map[string]any{"team": "core"},
		"request": map[string]any{"host": "api.example.com"},
	})
	fmt.Println(decision.Effect, err)
	// Output: allow <nil>
}
