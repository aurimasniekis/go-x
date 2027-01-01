# policy/core

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/policy/core.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/policy/core)

Policy engine: compile rules written in Go, JSON or YAML and evaluate them to
structured decisions with obligations and an explanation. The package name is
`policy`.

## Install

```sh
go get github.com/aurimasniekis/go-x/policy/core@latest
```

## Usage

```go
engine, err := policy.New(policy.WithObligationType("credential.use", &policy.Schema{
    Type:   policy.TypeObject,
    Fields: map[string]*policy.Schema{"reference": {Type: policy.TypeString, Required: true}},
}, policy.Repeat))

schema, err := policy.SchemaOf[Request]()
access, err := policy.ParseYAML(file)
program, err := engine.Compile(ctx, policy.Set{Layers: []policy.Layer{
    {Name: "organization", Mode: policy.Guard, Policies: organization},
    {Name: "project", Mode: policy.Grant, Policies: []policy.Policy{access}},
}}, schema)

decision, err := program.Evaluate(ctx, request)
if err != nil {
    return err // the decision permits nothing
}
if err := decision.Permit("credential.use"); err != nil {
    return err // denied, approval required or unknown obligation
}
```

A policy:

```yaml
apiVersion: policy/v1
id: repository-access
default: {effect: deny, reason: No rule allows this}
rules:
  - id: archived
    when: resource.archived
    result: {effect: deny, reason: Repository is archived}
  - id: read-own-project
    when: request.action == "read" and resource.project == subject.project
    result:
      effect: allow
      obligations:
        - type: credential.use
          parameters: {reference: source-host/readonly}
```

## What it does

- One model for Go, JSON and YAML, with one digest.
- Layers: a guard can only restrict, a grant can allow, so a project policy
  cannot weaken an organization one.
- Effects `deny`, `require_approval` and `allow` with obligations, or typed
  application results.
- A missing attribute is an error, never `nil`.
- A static cost bound on every compiled set.
- `Explain` with attribute values, sensitive ones redacted.

## Editors

- `Problems(err)` lists every problem with a path, line and column (in Unicode
  code points); parse with `ParseYAMLSource` to place compile errors, also
  inside block strings.
- `DocumentSchema()`, `Schema.JSONSchema()` and `Engine.Vocabulary` describe what
  may be written, for completion.

```go
access, source, err := policy.ParseYAMLSource("access.yaml", data)
// ...
_, err = engine.Compile(ctx, set, schema)
for _, p := range policy.Problems(err, source) {
    fmt.Printf("%s:%d:%d %s\n", p.Document, p.Line, p.Column, p.Message)
}
```

## Testing, comparing and trying

- [policytest](policytest/suite.go): test files with expected decisions, rule
  coverage, and a comparison of two sets that lists what is newly allowed or
  denied, which obligations changed and what starts or stops failing.
- [playground](playground/handler.go): an HTTP handler with its own engine,
  tight limits and no functions of the application, for an authoring page.
- [cmd/policy](cmd/policy/run.go): validate, evaluate, explain, test and
  compare policy files, with documented exit codes.

```sh
go run github.com/aurimasniekis/go-x/policy/core/cmd/policy@latest help
```

## Guides

- [Writing policies](docs/writing-policies.md): the file format, layers,
  strategies and expressions.
- [Enforcing decisions](docs/enforcing-decisions.md): schemas, obligations,
  errors, Explain and the security checklist.
- [Limits](docs/limits.md): the bounds, the cost model and what is not
  promised.
- [Testing and comparing policies](docs/testing-policies.md): test files,
  coverage, comparison and the `policy` command.
- [Playground handler](docs/playground.md): routes, bounds and what is not
  promised.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
