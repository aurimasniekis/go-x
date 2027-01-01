---
title: Writing policies
weight: 10
summary: "The file format, layers, rule strategies, results and the expression language."
---

A policy is a list of rules. The Go types, JSON and YAML describe one model,
and the same policy written any of the three ways has one digest.

## The file

```yaml
apiVersion: policy/v1        # required in files
id: repository-access        # [a-z0-9][a-z0-9._-]*, at most 128 characters
strategy: deny_overrides     # the default
params:                      # constants, visible as params.<name>
  max_size: 100
default:                     # used when no rule matched
  effect: deny
  reason: No rule allows this
rules:
  - id: archived
    when: resource.archived  # no "when" means the rule always matches
    result: {effect: deny, reason: Repository is archived}
  - id: small-write
    when: request.action == "write" and request.size <= params.max_size
    result:
      effect: require_approval
      obligations:
        - type: approval.require
          parameters: {approvers: maintainers, count: 1}
```

`name`, `description`, `version` and `labels` are free for the application.
A `disabled` policy or rule is still compiled, then skipped. A policy never
says which layer it is in: the application does.

Files are read strictly. Unknown fields, duplicate keys, a second document and
files over 1 MiB are errors. YAML anchors, aliases, merge keys, explicit tags
and keys that are not strings are refused, and so are unquoted values JSON
would read differently: dates, octal or hexadecimal numbers, `.inf`. Quote
them to mean text.

## Results

A result has either an `effect` or a `type`, and one set uses only one of the
two kinds.

- `effect` is `allow`, `require_approval` or `deny`. `obligations` must be
  carried out by the enforcer; `advice` may be ignored. A deny has neither.
- `type` names an application result registered with `WithResultType`.
  `parameters` are literals; `compute` maps a parameter name to an expression.
  Typed results need the `first_applicable`, `highest_priority` or
  `collect_all` strategy, and their set has exactly one layer. With several
  policies in it, their results are concatenated, and any failure fails all.

`reason` is fixed text carried into the decision. Expressions stand only in
`when` and `compute`, never inside other strings, so data cannot become code.

## Strategies

"Error" is a rule whose expression failed; the policy is then indeterminate.

| Strategy | Result |
| --- | --- |
| `deny_overrides` | deny, else error, else require_approval, else allow |
| `allow_overrides` | allow, else error, else require_approval, else deny |
| `first_applicable` | the first rule that matches or fails |
| `highest_priority` | the highest `priority` with a match or failure, as deny_overrides within it; two typed matches of one priority fail |
| `collect_all` | typed results only: every match in order; any failure fails |

The `default` applies only when no rule matched and none failed.

## Layers

Within a layer, policies combine like `deny_overrides`. Across layers:

- a **guard** layer can only restrict: its deny and require_approval count,
  its allow grants nothing;
- a **grant** layer can allow: at least one must give allow or
  require_approval, or the decision is deny;
- the most restrictive outcome wins, and a failure anywhere refuses unless
  some layer denies.

So adding a guard never makes a decision less strict. Adding a grant layer
can turn "nobody allowed" into allow: put upper limits in a guard. Order of
layers does not change the effect, only the order of reasons and obligations.

Obligations are those of every matched rule, in any layer, whose effect is no
stricter than its own policy's result: a decision that needs approval also
carries the obligations of a matching allow rule. With `first_applicable`
only the deciding rule takes part.

## Expressions

The language is a subset of [Expr](https://expr-lang.org/docs/language-definition).

- Values: `true`, `false`, `nil`, numbers, strings, lists such as `["a"]`.
- Operators: `and or not && || !`, `== != < > <= >=`, `+ - * / % **`,
  `in`, `contains`, `startsWith`, `endsWith`, `matches` (with a literal
  pattern), `c ? a : b`, `??`, `?.`, `[i]`.
- Comparisons chain: `0 < x < 100` means `0 < x and x < 100`, and `x` is
  charged twice.
- `string()` takes a single value. A list or an object does not compile, and an
  untyped value that turns out to be one fails the rule.
- Predicates: `all`, `any`, `none`, `one`, `count`, as in
  `any(subject.roles, # == "admin")` or `all(items, .size < 10)`.
- Functions: `len lower upper trim hasPrefix hasSuffix abs min max int float
  string duration date`. `date` takes one argument and reads UTC.
- Variables: the input fields, `params` and `now`.

Refused: method calls, `$env`, ranges, slices, map literals, `let`, `;`,
other built-in functions. A field named like a function (`count`, `date`)
hides that function.

Standard functions are off until `WithStandardFunctions` enables them:
`glob(pattern, name)`, `cidrContains(prefix, address)`,
`hostMatches(pattern, host)` and `semverCompare(a, b)`. An IPv4-mapped prefix
such as `::ffff:10.0.0.0/104` is an error. A trailing dot matters to
`hostMatches`: `example.com.` is not `example.com`.

## Numbers

Integer and duration overflow in `+`, `-`, `*`, negation and `abs` fails the
rule, and so does `int()` of a value out of range and `float()` of text meaning
NaN or infinity. Floating point follows IEEE 754: `/` by zero gives infinity or
NaN, which compare like any float, so check a divisor that comes from the
caller. Values of type `any` that are of different kinds are unequal, so `!=`
is true for them: declare the types you compare.

## Absent values

Reading an optional attribute that the input does not have is an error. It is
never `nil`, which would make `x.missing != 1` true. Say what absence means:

```text
(resource?.owner ?? "nobody") == subject.id   # resource or owner may be absent
(region ?? "eu") == "eu"                      # an optional input field
```

`?.` tolerates both the value before it being absent and the member after it,
and then gives `nil`. Most operators fail on `nil`, including `contains`,
`matches`, `startsWith`, `endsWith`, `in`, `string`, and `min` or `max` of an
empty list, so that `not` cannot turn "nothing there" into true. `==` and `!=`
do not, where the types allow it. With `Dynamic()` or untyped values,
`resource?.owner != subject.id` is true when the owner is absent; with both
declared as strings it is an evaluation error. Write what you mean, which
works with either schema:

```text
(resource?.owner ?? "") != subject.id                           # absent differs
resource?.owner != nil and resource?.owner != subject.id        # absent does not count
```
