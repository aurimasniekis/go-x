---
title: Testing and comparing policies
weight: 40
summary: "Test files, rule coverage, comparing two sets and the policy command."
---

Policies are code, so test them like code and look at what a change does before
it is activated. The package [policytest](../policytest/suite.go) does both in
Go; the [policy command](../cmd/policy/run.go) does them on files.

## Test files

```yaml
apiVersion: policy/test/v1
cases:
  - name: an owner reads
    now: "2027-01-01T00:00:00Z"        # optional; quote it
    input:
      subject: {project: a}
      resource: {project: a}
    expect:
      effect: allow                    # allow, require_approval, deny or none
      obligations:
        - {type: credential.use, parameters: {reference: source-host/readonly}}
      reasons: [repository-access/read-own-project]
  - name: nothing known
    input: {}
    expect: {error: indeterminate}     # or invalid_input
```

- `effect` is the effect of the decision. A case passes only with that effect.
- `obligations` are **all** the obligations, in any order. Without the key the
  decision must have none, so a new obligation makes tests fail.
- `results` are all typed results, in order. A case of a typed policy gives
  them and needs no `effect`.
- `reasons` are rules that must be among the reasons, as `<policy>/<rule>` or
  `<policy>/(default)`. Others may be there too. Advice is not checked.
- An unknown key, a case without an expectation and a file without cases are
  errors: nothing passes because it was misspelled.

In a Go test, [Check](../policytest/run.go) reports every failed case:

```go
suite, err := policytest.ParseYAML(file)
if err != nil {
    t.Fatal(err)
}
report := policytest.Check(t, program, suite)
if report.Coverage.Percent() < 80 {
    t.Errorf("rules not covered: %v", report.Coverage.Uncovered())
}
```

## Problems and editors

A test file that cannot be used gives every problem it can find, with the line
and column (in Unicode code points), through `policy.Problems(err)`:

```go
_, err := policytest.ParseYAML(data)
for _, p := range policy.Problems(err) {
    fmt.Printf("%d:%d %s: %s\n", p.Line, p.Column, p.Path, p.Message)
}
```

`policytest.DocumentSchema()` is the JSON Schema (2020-12) of a test file, for an
editor. It cannot say that case names are unique, which members of `expect` go
together, or whether an input fits the schema of a set; and it refuses `null`
where the parser reads it as absent.

## Coverage

A rule is covered when at least one case **matched** it; a default when it was
used. Disabled rules are left out. `Coverage` also counts how often a condition
did not hold or failed. A rule that was skipped, because another one had
already decided, counts nowhere.

Coverage says that a rule was reached, not that its condition is right.

## Comparing two sets

[Compare](../policytest/compare.go) evaluates each case with both programs at
the same time and ignores the expectations:

| List | A case is in it when |
| --- | --- |
| `NewlyAllowed` | the outcome is now `allow` and was not |
| `NewlyApproval` | it now needs an approval and did not: stricter than before `allow`, looser than before a refusal |
| `NewlyDenied` | it was allowed, or needed an approval, and is now refused |
| `ObligationsChanged` | the obligations differ |
| `ResultsChanged` | the typed results differ |
| `NewlyFailing` | the evaluation now fails and did not |
| `NoLongerFailing` | the evaluation failed and does not now |

A case that starts or stops failing is always different, with effects and with
typed results. The second direction matters for typed results: an application
that stopped on `ErrIndeterminate` may now carry on with no results.

Advice, reasons and the order of obligations are not compared. Neither is
`indeterminate` with `invalid_input`, which both fail, nor `deny` with `none`,
which both refuse. The comparison knows only the cases given: no difference does
not mean that the sets decide every input alike. Recorded real inputs make good
cases.

`WithMaxDetail` stops a run or comparison once what it would report is over a
size, with `ErrTooLarge`.

## The policy command

```sh
go run github.com/aurimasniekis/go-x/policy/core/cmd/policy@latest help
```

An application's obligation types, result types and schema are written in a set
file, next to the policies:

```yaml
apiVersion: policy/set/v1
schema: input-schema.yaml        # or "dynamic: true"
functions: [glob]                # standard functions, optional
obligations:
  credential.use:
    merge: repeat                # or single
    parameters:
      type: object
      fields: {reference: {type: string, required: true}}
limits: {max_steps: 4000000}     # only what the application changes
layers:
  - {name: organization, mode: guard, policies: ["organization/*.yaml"]}
  - {name: project, mode: grant, policies: ["project/*.yaml"]}
```

A set needs at least one layer. Paths are relative to the set file and cannot
leave its directory with `..`; symbolic links are followed. Functions an application registers in Go are not available: a set that uses one
does not compile here. Keep the set file in step with the application, since
the command checks only what the file says.

```sh
policy validate set.yaml
policy evaluate -handle credential.use set.yaml input.json
policy explain set.yaml input.json
policy test -min-coverage 100 set.yaml tests/*.yaml
policy compare set.yaml proposed/set.yaml tests/*.yaml
```

Flags come before the arguments. A set is read from a file: `-`, standard
input, is only for the input and for a test file. `-min-coverage` above 0 fails
for a set without enabled rules, which has nothing to cover.

Text from files and input can hold characters that move the cursor or hide
other text. The command prints line breaks, control characters and invisible
characters, such as bidirectional and zero width ones, as escapes like `\n` or
`\u202e`, also in its JSON, where they still decode to the same value.

### Exit codes

| Code | Meaning |
| --- | --- |
| 0 | valid; permitted; all tests passed; no difference |
| 1 | not permitted; a test failed or coverage is too low; the sets differ |
| 2 | wrong usage |
| 3 | a file cannot be read or used, or the policies do not compile |
| 4 | no decision: indeterminate or invalid input |

`validate` prints one line on standard error for each problem it finds, at most
20, as `file:line:column: path: message`:

```text
policies/access.yaml:7:15: /rules/0/when: unknown field rol of subject
```

The column, or the line and the column, are left out where they are not known. A
position that is only known within an expression is written
`file: path: line L, column C of the expression: message`.

`evaluate` and `explain` exit 0 only for a decision an enforcer could act on:
effect `allow` with every obligation named by `-handle`, or typed results. A
decision that needs an approval exits 1. So `policy evaluate ... && deploy`
does not run past a deny or an obligation nobody carries out.

`test` exits 0 when a case expects an error and gets it.
