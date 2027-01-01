package policytest_test

import (
	"fmt"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

// A test file that cannot be used says where.
func ExampleParseYAML_problems() {
	_, err := policytest.ParseYAML([]byte(`apiVersion: policy/test/v1
cases:
  - name: owner may read
    input: {}
    expect: {effect: permit}
`))
	for _, p := range policy.Problems(err) {
		fmt.Printf("%d:%d %s: %s\n", p.Line, p.Column, p.Path, p.Message)
	}
	// Output: 5:22 /cases/0/expect/effect: this must be one of none, allow, require_approval, deny
}

func ExampleDocumentSchema() {
	// Serve it to an editor of test files.
	fmt.Println(len(policytest.DocumentSchema()) > 0)
	// Output: true
}
