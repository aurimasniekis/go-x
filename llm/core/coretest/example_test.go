package coretest_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
)

// A Fake replays scripted replies and records the requests it got, so code
// built on core.Provider can be tested without a network.
func ExampleFake() {
	fake := coretest.NewFake(
		coretest.Step{Response: &core.Response{Parts: []core.Part{core.Text("pong")}, Stop: core.StopEndTurn}},
		coretest.Step{Err: &core.Error{Kind: core.ErrorKindRateLimited, Status: 429}},
	)
	req := &core.Request{Model: "m", Messages: []core.Message{core.User("ping")}}

	resp, _ := fake.Generate(context.Background(), req)
	fmt.Println(resp.Text())

	_, err := fake.Generate(context.Background(), req)
	fmt.Println(err)
	fmt.Println(len(fake.Calls()), "calls recorded")
	// Output:
	// pong
	// llm fake: rate limited (HTTP 429)
	// 2 calls recorded
}

// FakeFor builds a Fake from the protocol-neutral Scenario that the
// conformance suite also hands to adapter factories.
func ExampleFakeFor() {
	fake := coretest.FakeFor(coretest.Scenario{Text: "hello", Stop: core.StopEndTurn})
	req := &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}}
	resp, _ := core.Collect(fake.Stream(context.Background(), req))
	fmt.Println(resp.Text())
	// Output: hello
}
