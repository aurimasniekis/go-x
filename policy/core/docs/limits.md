---
title: Limits
weight: 30
summary: "Bounds on policies and input, the cost model and what is not promised."
---

## Defaults

Change them with `WithLimits`; a zero field keeps its default.

| Limit | Default |
| --- | --- |
| source of one expression | 4096 bytes |
| syntax nodes of one expression | 500 |
| rules of one policy | 200 |
| canonical form of a set's policies | 1 MiB |
| static steps of a set, and values walked by one evaluation | 2,000,000 |
| nested predicates | 2 |
| items of a list, members of a map | 1000 (a list field can allow fewer) |
| nesting of the input | 16 |
| bytes of a string | 4096 (a schema field can allow more) |
| input bytes: strings, keys and 8 per value | 1 MiB |

Parameters are held to the same limits as input.

## Cost

Compile adds up an upper bound of the steps of every expression in the set and
refuses a set above `MaxSteps`:

- every operation and value in an expression is a step, each time it can run: a
  predicate runs its body once per item, taken as the longest list allowed;
- a scan of text (`contains`, `lower`, `upper`, `trim`, `+` on strings, `int`,
  `float`, `date`, `duration`, `string`) and a registered function cost about
  2,000 for a 4 KiB string. A schema field that allows longer strings raises
  this for the whole set;
- `matches` costs that times one more for every 16 instructions of the
  compiled pattern, and a pattern of more than 1,000 instructions is refused.
  Short text has a floor of up to 200 steps, since a large program is slow on
  any text;
- `glob` costs that times one more for every 16 bytes of the pattern, taken as
  256 when the pattern is not a literal;
- comparing strings (`==`, `<`, `startsWith`, `hasPrefix` and the like) costs
  one step per KiB of the longest string allowed;
- `in` on a list, `count` and comparing two lists, objects or values of
  unknown type cost the longest list, and `min` and `max` cost that for each
  list they are given;
- `string()` takes a single value: of a list or an object it does not
  compile, and of an untyped value that turns out to be one it fails the rule;
- a function is charged by its longest argument.

`??` and `c ? a : b` between two lists keep the larger of their two bounds,
and none if either list has none; `[]` counts as empty. Between anything else
that is not the same kind of single value, nothing is assumed. A literal list
may not be longer than `MaxItems`.

Without `max_items`, `all(tags, # in allowed)` over two lists already takes
about half of the default budget.

One scan therefore fits in a loop over a full list, and two nested loops over
full lists do not fit at all.

## Nested loops

With 1,000 items, `all(a, all(b, # > 0))` is over 3,000,000 steps and does not
compile. The error names the cost and the limit. Either say that the lists are
shorter:

```go
type Input struct {
    A []int `json:"a" policy:"items=100"`
    B []int `json:"b" policy:"items=100"`
}
```

(`"max_items": 100` in a JSON schema, or `Limits.MaxItems` for every list), or
decide that the set may cost more:

```go
engine, err := policy.New(policy.WithLimits(policy.Limits{MaxSteps: 6_000_000}))
```

## Counted while running

A schema does not say how much a nested or `any` value holds. So one evaluation
also counts the values that deep `==`, `!=` and `in`, `min`, `max` and function
arguments walk, up to `MaxSteps` in total. Past that the rule fails like any
other: the decision is indeterminate unless something else denies.

## What it costs in practice

The most expensive sets tried that the default limits accept, large regular
expressions matched over and over, took about a second to evaluate once on a
development machine. `BenchmarkWorstCase` has these shapes. It is a
measurement, not a bound.

## What is not promised

- **No deadline or CPU limit.** One expression is never interrupted. The
  context is checked between rules.
- **The step bound is not a time bound.** A step is not a fixed amount of
  work, and hardware differs. With untrusted policy authors, lower
  `MaxInputBytes` and `MaxSteps`, and measure.
- **No exact memory limit.** The expression library's budget covers some
  allocations, not all.
- **Registered functions are trusted.** Their time and memory are not bounded.

Policies are code. The bounds are there so that a mistake stays cheap, not to
run policies of people you do not trust at all.
