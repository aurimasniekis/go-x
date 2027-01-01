package policytest_test

import (
	"context"
	"fmt"
	"log"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

// compile builds a program from one policy written in YAML.
func compile(yaml string) *policy.Program {
	engine, err := policy.New()
	if err != nil {
		panic(err)
	}
	p, err := policy.ParseYAML([]byte("apiVersion: policy/v1\n" + yaml))
	if err != nil {
		panic(err)
	}
	set := policy.Set{Layers: []policy.Layer{{Name: "project", Mode: policy.Grant, Policies: []policy.Policy{p}}}}
	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{"role": {Type: policy.TypeString}}}
	program, err := engine.Compile(context.Background(), set, schema)
	if err != nil {
		panic(err)
	}
	return program
}

const current = `
id: access
default: {effect: deny}
rules:
  - {id: admins, when: role == "admin", result: {effect: allow}}
  - {id: interns, when: role == "intern", result: {effect: deny}}
`

// A test file holds inputs and what the policies should say about them. Run
// also says which rules no case reached.
func ExampleRun() {
	suite, err := policytest.ParseYAML([]byte(`
apiVersion: policy/test/v1
cases:
  - name: an admin may
    input: {role: admin}
    expect: {effect: allow}
  - name: a guest may not
    input: {role: guest}
    expect: {effect: allow}
`))
	if err != nil {
		log.Fatal(err)
	}
	report, err := policytest.Run(context.Background(), compile(current), suite)
	if err != nil {
		log.Fatal(err)
	}
	for _, f := range report.Failures {
		fmt.Println(f.Case, "-", f.Problems[0])
	}
	for _, r := range report.Coverage.Uncovered() {
		fmt.Println("not covered:", r.Policy, r.Rule)
	}
	fmt.Println(report.Passed(), report.Coverage.Percent())
	// Output:
	// a guest may not - outcome: got deny, want allow
	// not covered: access interns
	// false 66
}

// Compare shows what a change of policies does to known inputs before it is
// activated.
func ExampleCompare() {
	proposed := `
id: access
default: {effect: deny}
rules:
  - id: staff
    when: role in ["admin", "developer"]
    result: {effect: allow}
`
	var cases []policytest.Case
	for _, role := range []string{"admin", "developer", "guest"} {
		cases = append(cases, policytest.Case{Name: role, Input: map[string]any{"role": role}})
	}
	diff, err := policytest.Compare(context.Background(), compile(current), compile(proposed), cases)
	if err != nil {
		log.Fatal(err)
	}
	for i := range diff.NewlyAllowed {
		d := &diff.NewlyAllowed[i]
		fmt.Println("newly allowed:", d.Case, d.Before, "->", d.After)
	}
	fmt.Println(diff.Different, "of", diff.Total, "differ")
	// Output:
	// newly allowed: developer deny -> allow
	// 1 of 3 differ
}
