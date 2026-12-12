package headlesstest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

// This example creates a fake claude with [New] and points a headless
// Client at it with headless.WithBinary. [Serve] answers every prompt with
// "echo: " and the prompt. Afterwards [Fake.Calls] shows what the code
// under test passed: arguments, environment and standard input.
//
// The test binary is the fake, so its TestMain must call [Main] first.
func ExampleNew() {
	fake, err := headlesstest.New(headlesstest.Script{headlesstest.Serve()})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = fake.Close() }()

	client := headless.New(headless.WithBinary(fake.Path()), headless.WithAPIKey("test-key"))
	res, err := client.Run(context.Background(), "hi", headless.WithModel("haiku"))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(res.Result)

	calls, err := fake.Calls()
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	call := calls[0]
	key, _ := call.Getenv("ANTHROPIC_API_KEY")
	fmt.Println("model flag:", slices.Contains(call.Args, "--model=haiku"))
	fmt.Println("api key:", key)
	fmt.Println("prompt sent:", strings.Contains(call.Stdin[1], `"content":"hi"`))
	// Output:
	// echo: hi
	// model flag: true
	// api key: test-key
	// prompt sent: true
}

// This example scripts a session step by step to test code that uses the
// control protocol. [Expect] checks each request the code sends (here a
// model change, answered by [Respond]), [Request] sends a permission prompt
// to the code's handler, and [Emit] writes the turn's output. If the code
// sends something else, the step fails and the fake exits with status 97
// and a "headlesstest:" message, which the test sees as a
// headless.ExitError.
func ExampleScript() {
	fake, err := headlesstest.New(headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("control_request:set_model"),
		headlesstest.Respond(`{}`),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(headlesstest.SessionID)),
		headlesstest.Request(`{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"go test ./..."},"tool_use_id":"toolu_1"}`),
		headlesstest.Expect("control_response:success"),
		headlesstest.Emit(headlesstest.Assistant("All tests pass."), headlesstest.Result("All tests pass.")),
		headlesstest.WaitEOF(),
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = fake.Close() }()
	ctx := context.Background()

	client := headless.New(headless.WithBinary(fake.Path()))
	s, err := client.Start(ctx, headless.WithPermissionHandler(
		func(_ context.Context, r headless.PermissionRequest) (headless.PermissionDecision, error) {
			fmt.Println("allow", r.ToolName)
			return headless.Allow(nil), nil
		}))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = s.Close() }()

	if err := s.SetModel(ctx, "haiku"); err != nil {
		fmt.Println("error:", err)
		return
	}
	res, err := s.Ask(ctx, "Run the tests")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(res.Result)
	// Output:
	// allow Bash
	// All tests pass.
}

// This example tests how code reacts to a run that hit its budget:
// [ErrorResult] builds the error result the CLI writes, and Run returns
// it as a headless.ResultError.
func ExampleErrorResult() {
	fake, err := headlesstest.New(headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"),
		headlesstest.Emit(
			headlesstest.Init(headlesstest.SessionID),
			headlesstest.ErrorResult(headless.ResultErrorMaxBudgetUSD),
		),
		headlesstest.WaitEOF(),
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = fake.Close() }()

	client := headless.New(headless.WithBinary(fake.Path()))
	_, err = client.Run(context.Background(), "Rewrite everything", headless.WithMaxBudgetUSD(0.01))
	if re, ok := errors.AsType[*headless.ResultError](err); ok {
		fmt.Println(re.Subtype)
	}
	// Output:
	// error_max_budget_usd
}
