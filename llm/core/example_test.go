package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
)

// A Request is plain data: build it, validate it, and hand it to any
// provider. Nil pointers mean "use the provider's default".
func ExampleRequest() {
	maxTokens := 256
	req := &core.Request{
		Model:           "example-model",
		System:          []core.Part{core.Text("You are terse.")},
		Messages:        []core.Message{core.User("What is the weather in Paris?")},
		MaxOutputTokens: &maxTokens,
		Tools: []core.Tool{{
			Name:        "get_weather",
			Description: "Current weather for a city.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
		}},
	}
	fmt.Println(req.Validate())
	fmt.Println(core.Requirements(req).Tools)
	// Output:
	// <nil>
	// yes
}

// Collect folds a stream of events into a Response. Here a fake provider
// replays a scripted reply; real providers come from the llm/* adapter
// modules.
func ExampleCollect() {
	fake := coretest.NewFake(coretest.Step{Response: &core.Response{
		Parts: []core.Part{core.Text("Hello!")},
		Stop:  core.StopEndTurn,
		Usage: core.Usage{Input: core.Int64(9), Output: core.Int64(2)},
	}})
	req := &core.Request{Model: "m", Messages: []core.Message{core.User("Hi")}}

	resp, err := core.Collect(fake.Stream(context.Background(), req))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(resp.Text(), resp.Stop, *resp.Usage.Output)
	// Output: Hello! end_turn 2
}

// A tool-use turn: run the tools the model asked for and send the results
// back in the next request.
func ExampleResponse_ToolCalls() {
	resp := &core.Response{
		Parts: []core.Part{core.ToolCallPart("call_1", "get_weather", json.RawMessage(`{"city":"Paris"}`))},
		Stop:  core.StopToolUse,
	}
	history := []core.Message{core.User("Weather in Paris?"), resp.Message()}
	for _, call := range resp.ToolCalls() {
		var args struct{ City string }
		if err := call.Decode(&args); err != nil {
			fmt.Println(err)
			return
		}
		result := core.ToolResultText(call.ID, "18 C and sunny in "+args.City, false)
		history = append(history, core.Message{Role: core.RoleTool, Parts: []core.Part{result}})
	}
	fmt.Println(len(history), history[2].Role)
	// Output: 3 tool
}

// DecodeJSON turns a structured-output reply into a Go value.
func ExampleDecodeJSON() {
	resp := &core.Response{Parts: []core.Part{core.Text(`{"city":"Paris","celsius":18}`)}}
	type weather struct {
		City    string `json:"city"`
		Celsius int    `json:"celsius"`
	}
	w, err := core.DecodeJSON[weather](resp)
	fmt.Println(w.City, w.Celsius, err)
	// Output: Paris 18 <nil>
}

// Pricing.Cost is exact: integer units of 1e-10 currency units, rounded
// half to even. The module ships no prices; supply your own.
func ExamplePricing_Cost() {
	price := core.Pricing{Currency: "USD", Input: "3", Output: "15", CacheRead: "0.30"}
	usage := core.Usage{
		Input:              core.Int64(12_000), // includes the cached tokens
		Output:             core.Int64(800),
		CacheRead:          core.Int64(10_000),
		InputIncludesCache: true,
	}
	cost, err := price.Cost(usage)
	fmt.Println(cost, err)
	// Output: 0.021 USD <nil>
}

// Failures are *core.Error values: branch on the kind with the sentinels,
// read the details with errors.As.
func ExampleError() {
	var err error = &core.Error{
		Kind: core.ErrorKindRateLimited, Provider: "example", Status: 429, RetryAfter: 7e9,
	}
	if errors.Is(err, core.ErrRateLimited) {
		var ce *core.Error
		errors.As(err, &ce)
		fmt.Println("retry in", ce.RetryAfter, "retryable:", ce.Retryable())
	}
	// Output: retry in 7s retryable: true
}

// Requirements derives what a request needs; Capabilities.Missing checks a
// model against it. A router skips models that lack a capability and keeps
// the ones that merely might have it.
func ExampleCapabilities_Missing() {
	req := &core.Request{
		Model: "m",
		Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{
			core.Text("What is in this picture?"),
			core.ImageURL("https://example.com/cat.png"),
		}}},
	}
	model := core.Capabilities{Tools: core.Yes, Vision: core.No}
	missing, unknown := model.Missing(core.Requirements(req))
	fmt.Println(missing, unknown)
	// Output: [vision] []
}
