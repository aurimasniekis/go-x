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
| static steps of a set | 2,000,000 |
| nested predicates | 2 |
| items of a list, members of a map | 1000 |
| nesting of the input | 16 |
| bytes of a string | 4096 (a schema field can allow more) |
| input bytes: strings, keys and 8 per value | 1 MiB |

Parameters are held to the same limits as input.

## Cost

Compile adds up an upper bound of the steps of every expression in the set and
refuses a set above `MaxSteps`:

- a predicate runs its body once per item, taken as the longest list allowed:
  nested twice, 1000 × 1000;
- an operation that scans text (`matches`, `contains`, `lower`, `upper`,
  `trim`, `+` on strings, `int`, `float`, `date`, `duration`, `string`) and a
  registered function cost about 2,000 for the longest string, so one fits in
  a loop over a full list and none in a doubly nested one. A schema field that
  allows longer strings raises this for the whole set;
- `in` on a list and comparing two lists, objects or values of unknown type
  cost the longest list.

## What is not promised

- **No deadline or CPU limit.** One expression is never interrupted. The
  context is checked between rules.
- **The step bound is not a time bound.** A step is not a fixed amount of
  work. Comparing two deeply nested values is charged as one pass over a list,
  although it walks the whole structure. With untrusted policy authors or very
  large inputs, lower `MaxInputBytes` and `MaxSteps`, and measure.
- **No exact memory limit.** The expression library's budget covers some
  allocations, not all.
- **Registered functions are trusted.** Their time and memory are not bounded.

Policies are code. The bounds are there so that a mistake stays cheap, not to
run policies of people you do not trust at all.
