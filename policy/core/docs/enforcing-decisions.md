---
title: Enforcing decisions
weight: 20
summary: "Input schemas, obligations, errors, Explain and a security checklist."
---

## Input and schema

```go
schema, err := policy.SchemaOf[Request]()    // from a struct and its json tags
schema, err := policy.ParseSchema(jsonBytes) // for applications without types
program, err := engine.Compile(ctx, set, schema)
decision, err := program.Evaluate(ctx, input) // the struct or a map[string]any
```

A name the schema does not declare does not compile, and an input with a
missing required field, a wrong type or an undeclared field is refused with
`ErrInvalidInput`.

In `SchemaOf` a field is required unless it is a pointer or has `omitempty` or
`omitzero`. The tag `policy:"..."` takes `required`, `optional`, `sensitive`,
`max=<bytes>` for strings, also those of a list or map, and `items=<count>` for
lists. An embedded struct takes only `sensitive`, which covers all its fields. A struct field is absent exactly when `encoding/json` would
leave it out under `omitempty`, and also under `omitzero`; a nil slice or map
is empty, and a nil pointer is absent.

The schema written as JSON:

```json
{"type": "object", "fields": {
  "subject": {"type": "object", "required": true, "fields": {
    "id": {"type": "string", "required": true},
    "token": {"type": "string", "sensitive": true}
  }},
  "labels": {"type": "object", "open": true, "items": {"type": "string"}}
}}
```

A schema may carry a `description` on any value; `SchemaOf` takes it from the tag
`policydoc:"..."`. It changes nothing about what is accepted, and editors see it
in `Schema.JSONSchema()` and `Engine.Vocabulary` (see
[Writing policies](writing-policies.md)).

A field of type `any` and an `open` object turn static checks off below them;
a value there is only checked when a rule reads it. `policy.Dynamic()` is open
everywhere: a misspelled name then fails only at run time, and times in it are
plain strings. Do not use it for security decisions.

## Obligations

Register every obligation type with the schema of its parameters and how
several merge: `Repeat` (each applies) or `Single` (identical ones become one;
different ones make the decision indeterminate). A policy using an
unregistered type does not compile.

`Decision.Permit(handled...)` returns nil only for an allow whose every
obligation type you named. Naming a type is your promise to carry it out.
After consuming an approval for the exact operation, call `PermitApproved`.

## Errors

| Case | `Evaluate` returns |
| --- | --- |
| a rule or default decided | the decision, nil error; `Reasons` name the rules |
| nothing matched | deny with reason `no_match`, nil error |
| only guards matched | deny with reason `no_grant`, nil error |
| typed set, nothing matched | no results, reason `no_match`, nil error |
| input refused | zero decision, `ErrInvalidInput` |
| a needed rule failed | zero decision, `ErrIndeterminate` wrapping `*EvalError` |
| a rule failed but a layer denies anyway | the deny, nil error; the failure reaches `Explain` and the observer |
| context ended | zero decision, the context's error |

The zero decision permits nothing, so ignoring an error still refuses. Rules
after a deciding deny are not run, so their failures are not seen.

Each reason carries the digest of its policy, and `Decision.Revision` that of
the whole set, parameter overrides applied. Neither covers the schema, the
limits or registered functions.

## Explain

`program.Explain(ctx, input)` returns the decision and a `Trace`: every layer,
policy and rule with its state, why a rule was skipped, and the values of the
attributes it reads. It runs the same code as `Evaluate`. `Trace.Text()`
prints it and it encodes to JSON.

A trace holds input values. Mark secrets `sensitive` in the schema: those and
everything below them are shown as `[redacted]`. A value you copy into a
field that is not marked is not redacted, and a decision's computed
parameters are your data, not redacted. Error texts hold names and positions
only. Errors from registered functions are dropped for the same reason.

## Replay

`policy.At(t)` sets `now` for one call, so a recorded input and time give the
same decision from the same program.

## Checklist

- Keep what the application vouches for (`subject`, `resource`,
  `environment`) apart from what the caller sent (`request`). The engine does
  not enforce this.
- Use a typed schema, and mark secrets sensitive.
- Put upper limits in guard layers, chosen by code, not by the policy author.
- Call `Permit` and handle its error; never branch on `Effect` alone.
- Keep registered functions pure and bounded.
