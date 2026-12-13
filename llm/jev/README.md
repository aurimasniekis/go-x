# llm/jev

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/jev.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/jev)

Typed client for Jev, TypeSafe AI's System One decision model. Jev is not a chat model: you send a state (a string, a JSON object or an array of strings) plus typed questions, and get back a probability distribution per question with the derived choice, score and confidence. Questions are answered in parallel, up to 64k tokens per request.

The module speaks the vendor's public HTTP API with the standard library only, has its own small interface (it is not a chat `core.Provider`), and reuses `llm/core` for errors, usage and exact cost. The `jevtest` package is a fake server for tests.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/jev@latest
```

## Usage

```go
type Team string

const (
    Billing Team = "billing"
    Support Team = "support"
)

c, err := jev.New(os.Getenv("TYPESAFE_API_KEY")) // jev-latest, 3 attempts, 60s per attempt

team := jev.Choice("team", "Which team should handle this?",
    jev.Opt(Billing, "charges, invoices, refunds"),
    jev.Opt(Support, "how-to questions and bugs"))
urgency := jev.Score("urgency", "How urgent is this?", "can wait", "this week", "today")
refund := jev.Noul("refund", "Does the customer ask for a refund?")

res, err := c.Decide(ctx, jev.Object(ticket), team, urgency, refund) // one request, three answers

t, _ := team.Answer(res)    // t.Value is a Team; t.Probabilities, t.Confidence
u, _ := urgency.Answer(res) // u.Score (0..2), u.Levels with probabilities
r, _ := refund.Answer(res)  // r.Probability; r.Yes(0.9)
```

Failures are `*core.Error` values: `errors.Is(err, core.ErrRateLimited)`, `core.ErrAuthentication`, `core.ErrContextLength` and so on; a rejected request also carries a `*jev.ValidationError`. `res.Cost(core.Pricing{...})` prices the call from a price list you supply; the module ships no prices.

Rate limits, overload and refused connections are retried with backoff; failures after which the service may have processed the request are not, unless `WithRetryAmbiguous` is set.

Images and Box questions (a beta feature of the service) are not supported yet.

## Guides

- [Questions and answers](docs/questions.md): writing narrow questions, reading probabilities and confidence, routing on thresholds.
- [Errors and retries](docs/errors-and-retries.md): error kinds, validation details, what is retried and why.
- [Testing with jevtest](docs/testing.md): a fake server, scripted replies and the conformance suite.
- [Consulting Jev from a router decision](docs/router-decision.md): using Jev as the decision step of a model router, with no coupling between the modules.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
