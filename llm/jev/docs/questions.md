---
title: Questions and answers
weight: 10
summary: "Writing narrow Noul, Choice and Score questions, reading probabilities and confidence, and routing on thresholds."
---

## Three question types

| Builder | Asks | Answer |
| ------- | ---- | ------ |
| `jev.Noul(name, instructions)` | Is this true? | `Probability` of yes, 0 to 1 |
| `jev.Choice[T](name, instructions, opts...)` | Which one of these? | `Value` (a `T`), `Probabilities`, `Confidence` |
| `jev.Score(name, instructions, levels...)` | Which level? | `Score` (expected level), `Levels` with probabilities, `Confidence` |

The `name` is yours: it keys the question in the request and the answer in the
response and is never shown to the model. Keep the question value you built;
its `Answer(res)` method reads the typed answer. A name that is missing from
the reply gives `ErrNoAnswer`; an answer of the wrong type, or a choice you did
not offer, gives `ErrAnswerMismatch` (which also matches `core.ErrProtocol`).

```go
type Tone string

const (
    Calm  Tone = "calm"
    Angry Tone = "angry"
)

tone := jev.Choice("tone", "What is the tone of this message?",
    jev.Opt(Calm, "A neutral or polite message"),
    jev.Opt(Angry, "An upset or hostile message"))
```

Limits: a Choice has 1 to 255 options, a Score 1 to 10 levels; `Decide` checks
them before sending.

## Ask narrow questions, batch them

Each question is judged independently against the same state, so asking many
costs about the same time as one. Prefer several atomic questions (market
size, feasibility, differentiation) and combine them with weights in your own
code over one compound question. Questions that depend on another answer need
a second `Decide` call.

The state is any content the questions refer to: `jev.Text`, `jev.Lines` (an
array of strings) or `jev.Object` (a struct or map). Structure the state the
way the questions talk about it.

## Probability versus confidence

For a Choice, `Probabilities` says how likely each option is; `Confidence` is
the service's separate certainty about its pick. Route on both: act when the
probability clears a threshold that fits the risk of the action and the
confidence is not low, and send the rest to a person or a stronger model.

```go
a, _ := team.Answer(res)
switch {
case a.Confidence < 0.5:
    escalate()
case a.Probability(a.Value) < 0.8:
    askForClarification(a.Ranked()[:2])
default:
    route(a.Value)
}
```

A Choice always picks one of its options, even when none fits. Pair it with a
Noul that asks whether any option fits, and ignore the choice when that
probability is low.

## Raw fields

Every answer keeps the JSON the service sent in `Raw`, and `Result.Raw` holds
the whole body, so fields added by newer models are not lost.

## Limits

A request may hold 64k tokens (state plus all questions), and 32k for the
state plus the longest single question. `jev.WithLongContext(true)` raises both
to 262k tokens at the same price per token. An overlong request fails with
`core.ErrContextLength`. The module does not count tokens; `Result.Usage` holds
what the service billed.
