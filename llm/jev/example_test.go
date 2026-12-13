package jev_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/jev"
	"github.com/aurimasniekis/go-x/llm/jev/jevtest"
)

// Team is the closed set a Choice question picks from. Any string-based
// type works; answers come back as the same constants.
type Team string

const (
	Billing Team = "billing"
	Support Team = "support"
)

// exampleClient returns a client for a fake server that answers with the
// scripted replies; a real program passes its API key and uses the default
// base URL.
func exampleClient(replies ...jevtest.Reply) (c *jev.Client, closeFn func()) {
	s := jevtest.Start()
	s.Enqueue(replies...)
	c, err := jev.New(jevtest.APIKey, jev.WithBaseURL(s.URL), jev.WithMaxAttempts(1))
	if err != nil {
		panic(err)
	}
	return c, s.Close
}

// Decide sends one state and several questions in a single request and
// reads typed answers back from the questions that were asked.
func ExampleClient_Decide() {
	c, done := exampleClient(jevtest.OK("jev-1.14.0", 120, 12, map[string]jevtest.Answer{
		"team":    jevtest.Choice("billing", 0.9, map[string]float64{"billing": 0.95, "support": 0.05}),
		"urgency": jevtest.Score(1.7, 0.55, []string{"can wait", "this week", "today"}, []float64{0.1, 0.1, 0.8}),
		"refund":  jevtest.Noul(0.98),
	}))
	defer done()

	team := jev.Choice("team", "Which team should handle this?",
		jev.Opt(Billing, "charges, invoices, refunds"),
		jev.Opt(Support, "how-to questions and bugs"))
	urgency := jev.Score("urgency", "How urgent is this?", "can wait", "this week", "today")
	refund := jev.Noul("refund", "Does the customer ask for a refund?")

	res, err := c.Decide(context.Background(), jev.Object(map[string]string{
		"message":  "I was charged twice. Please refund the extra charge.",
		"order_id": "A-104",
	}), team, urgency, refund)
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	t, _ := team.Answer(res)
	u, _ := urgency.Answer(res)
	r, _ := refund.Answer(res)
	fmt.Printf("team=%s p=%.2f confidence=%.1f\n", t.Value, t.Probability(t.Value), t.Confidence)
	fmt.Printf("urgency=%.1f of %d levels\n", u.Score, len(u.Levels))
	fmt.Printf("refund requested: %v\n", r.Yes(0.9))
	fmt.Println("model:", res.Model, "input tokens:", *res.Usage.Input)
	// Output:
	// team=billing p=0.95 confidence=0.9
	// urgency=1.7 of 3 levels
	// refund requested: true
	// model: jev-1.14.0 input tokens: 120
}

// Choice builds a question over a closed set of your own type.
func ExampleChoice() {
	q := jev.Choice("team", "Which team?",
		jev.Opt(Billing, "charges and invoices"),
		jev.Opt(Support, "everything else"))
	fmt.Println(q.Name())
	// Output: team
}

// Failures are *core.Error values: branch on the sentinel, and on
// *jev.ValidationError for rejected requests.
func ExampleClient_Decide_errors() {
	c, done := exampleClient(jevtest.Invalid([]any{"body", "state"}, "Field required", "missing"))
	defer done()
	_, err := c.Decide(context.Background(), jev.Text("hello"), jev.Noul("n", "Is this a greeting?"))

	var ve *jev.ValidationError
	fmt.Println(errors.Is(err, core.ErrInvalidRequest), errors.As(err, &ve))
	fmt.Println(ve.Issues[0].Loc, "-", ve.Issues[0].Message)
	// Output:
	// true true
	// body.state - Field required
}

// Result.Cost prices the call with a price list you supply; Jev bills input
// tokens only. The module ships no prices.
func ExampleResult_Cost() {
	c, done := exampleClient(jevtest.OK("jev-1.14.0", 2_000_000, 40, map[string]jevtest.Answer{"n": jevtest.Noul(0.5)}))
	defer done()
	res, _ := c.Decide(context.Background(), jev.Text("x"), jev.Noul("n", "?"))

	cost, err := res.Cost(core.Pricing{Currency: "USD", Input: "0.042", Output: "0"})
	fmt.Println(cost, err)
	// Output: 0.084 USD <nil>
}

// Lines builds a state from an array of strings.
func ExampleLines() {
	b, _ := jev.Lines("first message", "second message").MarshalJSON()
	fmt.Println(string(b))
	// Output: ["first message","second message"]
}
