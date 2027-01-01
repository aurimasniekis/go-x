package policy_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/policy/core"
)

// An editor parses with a source, so that compile errors have a line and a
// column, and shows every problem at once.
func ExampleProblems() {
	document := []byte(`apiVersion: policy/v1
id: access
rules:
  - id: owner
    when: |
      subject.project == resource.project and
      subject.rol == "owner"
    result: {effect: allow}
  - id: archived
    when: resource.archived
    result: {effect: forbid}
`)
	_, _, err := policy.ParseYAMLSource("access.yaml", document)
	for _, p := range policy.Problems(err) {
		fmt.Printf("%d:%d %s: %s\n", p.Line, p.Column, p.Path, p.Message)
	}

	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{
		"subject": {Type: policy.TypeObject, Required: true, Fields: map[string]*policy.Schema{
			"project": {Type: policy.TypeString, Required: true},
			"role":    {Type: policy.TypeString, Required: true},
		}},
		"resource": {Type: policy.TypeObject, Required: true, Fields: map[string]*policy.Schema{
			"project":  {Type: policy.TypeString, Required: true},
			"archived": {Type: policy.TypeBool, Required: true},
		}},
	}}
	access, source, err := policy.ParseYAMLSource("access.yaml", []byte(`apiVersion: policy/v1
id: access
rules:
  - id: owner
    when: |
      subject.project == resource.project and
      subject.rol == "owner"
    result: {effect: allow}
  - id: archived
    when: resource.archive
    result: {effect: deny}
`))
	if err != nil {
		fmt.Println(err)
		return
	}
	engine, err := policy.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = engine.Compile(context.Background(), policy.Set{Layers: []policy.Layer{
		{Name: "project", Mode: policy.Grant, Policies: []policy.Policy{access}},
	}}, schema)
	for _, p := range policy.Problems(err, source) {
		fmt.Printf("%s:%d:%d %s/%s: %s\n", p.Document, p.Line, p.Column, p.Policy, p.Rule, p.Message)
	}
	// Output:
	// 11:22 /rules/1/result/effect: this must be one of none, allow, require_approval, deny
	// access.yaml:7:15 access/owner: unknown field rol of subject
	// access.yaml:10:20 access/archived: unknown field archive of resource
}

func ExampleSchema_JSONSchema() {
	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{
		"token": {Type: policy.TypeString, Required: true, Sensitive: true, MaxLength: 64, Description: "A token"},
	}}
	b, err := schema.JSONSchema()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(b))
	// Output:
	// {"$schema":"https://json-schema.org/draft/2020-12/schema","additionalProperties":false,"properties":{"token":{"description":"A token","maxLength":64,"type":"string","x-sensitive":true}},"required":["token"],"type":"object"}
}

func ExampleDocumentSchema() {
	// Serve it to an editor that validates and completes YAML or JSON.
	fmt.Println(len(policy.DocumentSchema()) > 0)
	// Output: true
}

func ExampleEngine_Vocabulary() {
	engine, err := policy.New(policy.WithStandardFunctions(policy.FuncGlob))
	if err != nil {
		fmt.Println(err)
		return
	}
	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{
		"user": {Type: policy.TypeObject, Required: true, Fields: map[string]*policy.Schema{
			"groups": {Type: policy.TypeList, Items: &policy.Schema{Type: policy.TypeString}},
		}},
	}}
	v, err := engine.Vocabulary(context.Background(), schema, 0, policy.Policy{ID: "access", Params: map[string]any{"limit": 3}})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, a := range v.Attributes {
		fmt.Println(a.Name, a.Type)
	}
	for _, p := range v.Parameters {
		fmt.Println(p.Policy, p.Attributes[0].Name, p.Attributes[0].Type)
	}
	for _, f := range v.Functions {
		if !f.Builtin {
			fmt.Println(f.Signature)
		}
	}
	// Output:
	// now time
	// user object
	// user.groups list
	// user.groups[] string
	// access params.limit int
	// glob(string, string) bool
}

func ExampleParseSchemaYAML() {
	_, err := policy.ParseSchemaYAML([]byte("type: object\nfields:\n  name: {type: text}\n"))
	p := policy.Problems(err)[0]
	fmt.Println(p.Line, p.Column, p.Path)
	// Output: 3 16 /fields/name/type
}
