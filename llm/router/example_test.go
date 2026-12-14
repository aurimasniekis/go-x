package router_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/router"
)

func reply(text string) coretest.Step {
	return coretest.Step{Response: &core.Response{Parts: []core.Part{core.Text(text)}, Stop: core.StopEndTurn}}
}

// A router tries its candidates in order and fails over when the first one
// is overloaded. The Decision, given to the observer, says what happened.
func Example() {
	primary := coretest.NewFake(coretest.Step{Err: &core.Error{Kind: core.ErrorKindOverloaded, Status: 529}})
	primary.ProviderName = "primary"
	backup := coretest.NewFake(reply("hello from the backup"))
	backup.ProviderName = "backup"

	r, err := router.New(
		[]router.Candidate{{Provider: primary}, {Provider: backup}},
		router.WithRetry(router.RetryPolicy{MaxAttempts: 1}), // no retries, to keep the example instant
		router.WithObserver(func(d router.Decision) {
			for i := range d.Tried {
				a := &d.Tried[i]
				fmt.Printf("%s attempt %d: next=%s\n", a.Candidate, a.Number, a.Next)
			}
		}),
	)
	if err != nil {
		panic(err)
	}
	req := &core.Request{Model: "any", Messages: []core.Message{core.User("hi")}}
	resp, err := r.Generate(context.Background(), req)
	if err != nil {
		panic(err)
	}
	fmt.Println(resp.Text())
	// Output:
	// primary attempt 1: next=failover
	// backup attempt 1: next=done
	// hello from the backup
}

// A failure whose outcome is ambiguous (the provider may have done the
// work) is returned as it is: the router never replays it on another
// candidate unless RetryPolicy.RetryAmbiguous is set. DecisionOf recovers
// the routing record from the error.
func ExampleDecisionOf() {
	a := coretest.NewFake(coretest.Step{Err: &core.Error{Kind: core.ErrorKindTimeout, Executed: true}})
	a.ProviderName = "a"
	b := coretest.NewFake(reply("never asked"))
	b.ProviderName = "b"
	r, _ := router.New([]router.Candidate{{Provider: a}, {Provider: b}})

	req := &core.Request{Model: "any", Messages: []core.Message{core.User("charge the card")}}
	_, err := r.Generate(context.Background(), req)
	fmt.Println(errors.Is(err, core.ErrTimeout))

	dec, _ := router.DecisionOf(err)
	fmt.Println(len(dec.Tried), dec.Tried[0].Ambiguous, dec.Tried[0].Next, len(b.Calls()))
	// Output:
	// true
	// 1 true return 0
}

// Retry wraps a single provider with retries and backoff.
func ExampleRetry() {
	flaky := coretest.NewFake(
		coretest.Step{Err: &core.Error{Kind: core.ErrorKindRateLimited, Status: 429}},
		reply("second time lucky"),
	)
	policy := router.RetryPolicy{
		MaxAttempts: 3,
		Backoff:     backoff.Policy{Base: time.Millisecond, Max: time.Millisecond},
	}
	p := core.Wrap(flaky, router.Retry(policy))

	req := &core.Request{Model: "any", Messages: []core.Message{core.User("hi")}}
	resp, err := p.Generate(context.Background(), req)
	if err != nil {
		panic(err)
	}
	fmt.Println(resp.Text(), len(flaky.Calls()))
	// Output: second time lucky 2
}

// A stream fails over only before its first content event. Here the first
// candidate breaks before sending any content, so the caller sees a clean
// stream from the second one.
func ExampleRouter_Stream() {
	first := coretest.NewFake(coretest.Step{
		Events: []core.Event{{Kind: core.EventStart, ResponseID: "abandoned"}},
		Err:    &core.Error{Kind: core.ErrorKindUpstream, Status: 502},
	})
	first.ProviderName = "first"
	second := coretest.NewFake(reply("streamed from the second"))
	second.ProviderName = "second"
	r, _ := router.New([]router.Candidate{{Provider: first}, {Provider: second}},
		router.WithRetry(router.RetryPolicy{MaxAttempts: 1}))

	req := &core.Request{Model: "any", Messages: []core.Message{core.User("hi")}}
	resp, err := core.Collect(r.Stream(context.Background(), req))
	if err != nil {
		panic(err)
	}
	fmt.Println(resp.Text())
	// Output: streamed from the second
}

// Candidates declare what they support; requests that need more are not
// sent to them.
func ExampleCandidate() {
	text := coretest.NewFake(reply("text model"))
	text.ProviderName = "text"
	vision := coretest.NewFake(reply("vision model"))
	vision.ProviderName = "vision"
	r, _ := router.New([]router.Candidate{
		{Provider: text, Capabilities: core.Capabilities{Vision: core.No}},
		{Provider: vision, Capabilities: core.Capabilities{Vision: core.Yes}},
	})

	req := &core.Request{Model: "any", Messages: []core.Message{{
		Role:  core.RoleUser,
		Parts: []core.Part{core.Text("what is this?"), core.ImageURL("https://example.com/cat.png")},
	}}}
	resp, _ := r.Generate(context.Background(), req)
	fmt.Println(resp.Text())
	// Output: vision model
}

// A TokenBucket limits each candidate's request rate; a router skips a
// candidate whose bucket is empty.
func ExampleNewTokenBucket() {
	bucket, _ := router.NewTokenBucket(1, 2) // one per second, bursts of two
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for range 3 {
		ok, wait := bucket.Allow("primary", now)
		fmt.Println(ok, wait)
	}
	// Output:
	// true 0s
	// true 0s
	// false 1s
}
