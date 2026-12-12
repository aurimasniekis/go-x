package headless_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

// fakeClaude starts a fake claude playing s, so the examples run without
// a real CLI. Real code uses headless.New() or the zero Client.
func fakeClaude(s headlesstest.Script) (*headless.Client, func()) {
	f, err := headlesstest.New(s)
	if err != nil {
		panic(err)
	}
	return headless.New(headless.WithBinary(f.Path())), func() { _ = f.Close() }
}

func Example() {
	client, done := fakeClaude(headlesstest.Script{headlesstest.Serve()})
	defer done()

	res, err := client.Run(context.Background(), "hello",
		headless.WithModel("haiku"),
		headless.WithMaxTurns(1),
		headless.WithMaxBudgetUSD(0.05),
	)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(res.Result)
	fmt.Printf("$%.3f\n", res.TotalCostUSD)
	// Output:
	// echo: hello
	// $0.001
}

func ExampleClient_Query() {
	client, done := fakeClaude(headlesstest.Script{headlesstest.Serve()})
	defer done()

	for m, err := range client.Query(context.Background(), "stream this") {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		switch m := m.(type) {
		case *headless.SystemInit:
			fmt.Println("session", m.SessionID)
		case *headless.AssistantMessage:
			fmt.Println("assistant:", m.Text())
		case *headless.Result:
			fmt.Println("turns:", m.NumTurns)
		}
	}
	// Output:
	// session 11111111-2222-4333-8444-555555555555
	// assistant: echo: stream this
	// turns: 1
}

func ExampleClient_Start() {
	client, done := fakeClaude(headlesstest.Script{headlesstest.Serve()})
	defer done()
	ctx := context.Background()

	s, err := client.Start(ctx)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = s.Close() }()

	for _, q := range []string{"first", "second"} {
		res, err := s.Ask(ctx, q)
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		fmt.Println(res.Result)
	}
	if err := s.SetModel(ctx, "sonnet"); err != nil {
		fmt.Println("error:", err)
	}
	// Output:
	// echo: first
	// echo: second
}

func ExampleClient_Command() {
	cmd, err := headless.New().Command(
		headless.WithModel("haiku"),
		headless.WithAllowedTools("Read", "Bash(git status:*)"),
		headless.WithMaxTurns(3),
	)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(cmd.Path, strings.Join(cmd.Args, " "))
	// Output:
	// claude -p --output-format stream-json --input-format stream-json --verbose --allowedTools=Read,Bash(git status:*) --model=haiku --max-turns=3
}

func ExampleWithPermissionHandler() {
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Request(`{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"rm -rf build"},"tool_use_id":"toolu_1"}`),
		headlesstest.Expect("control_response"),
		headlesstest.Emit(headlesstest.Result("I left the build directory alone.")),
		headlesstest.WaitEOF(),
	})
	defer done()

	allowRead := func(_ context.Context, r headless.PermissionRequest) (headless.PermissionDecision, error) {
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(r.Input, &in)
		fmt.Printf("%s wants to run %q\n", r.ToolName, in.Command)
		if strings.HasPrefix(in.Command, "rm ") {
			return headless.Deny("Do not delete files.", false), nil
		}
		return headless.Allow(nil), nil
	}
	res, err := client.Run(context.Background(), "clean up", headless.WithPermissionHandler(allowRead))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(res.Result)
	// Output:
	// Bash wants to run "rm -rf build"
	// I left the build directory alone.
}

func ExampleWithHook() {
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Request(`{"subtype":"hook_callback","callback_id":"hook_0","input":{"hook_event_name":"PreToolUse","tool_name":"Write","tool_input":{"file_path":".env"}}}`),
		headlesstest.Expect("control_response"),
		headlesstest.Emit(headlesstest.Result("done")),
		headlesstest.WaitEOF(),
	})
	defer done()

	protect := func(_ context.Context, in headless.HookInput) (headless.HookOutput, error) {
		fmt.Println(in.Event, in.ToolName, string(in.ToolInput))
		return headless.HookOutput{
			HookSpecific: json.RawMessage(`{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"protected file"}`),
		}, nil
	}
	_, err := client.Run(context.Background(), "edit the config",
		headless.WithHook(headless.HookPreToolUse, "Write|Edit", protect))
	if err != nil {
		fmt.Println("error:", err)
	}
	// Output:
	// PreToolUse Write {"file_path":".env"}
}

func ExampleWithSDKMCPServer() {
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Request(`{"subtype":"mcp_message","server_name":"clock","message":{"jsonrpc":"2.0","id":1,"method":"tools/list"}}`),
		headlesstest.Expect("control_response"),
		headlesstest.Emit(headlesstest.Result("done")),
		headlesstest.WaitEOF(),
	})
	defer done()

	clock := headless.MCPHandlerFunc(func(_ context.Context, msg json.RawMessage) (json.RawMessage, error) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(msg, &req); err != nil {
			return nil, err
		}
		fmt.Println("mcp:", req.Method)
		return json.RawMessage(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"tools":[]}}`), nil
	})
	if _, err := client.Run(context.Background(), "what time is it?", headless.WithSDKMCPServer("clock", clock)); err != nil {
		fmt.Println("error:", err)
	}
	// Output:
	// mcp: tools/list
}

func ExampleDecode() {
	m, err := headless.Decode([]byte(`{"type":"assistant","session_id":"s1","message":{"id":"msg_1","model":"claude-haiku-4-5","content":[{"type":"text","text":"Hi!"},{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"go.mod"}}]}}`))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	a, ok := m.(*headless.AssistantMessage)
	if !ok {
		return
	}
	fmt.Println(m.Type(), a.Model, a.Text())
	for _, u := range a.ToolUses() {
		fmt.Println(u.Name, string(u.Input))
	}
	// Output:
	// assistant claude-haiku-4-5 Hi!
	// Read {"file_path":"go.mod"}
}
