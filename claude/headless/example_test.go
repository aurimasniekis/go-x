package headless_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"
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

// This example sends one prompt with [Client.Run] and prints the answer
// and what it cost. Limits such as [WithMaxTurns] and [WithMaxBudgetUSD]
// keep an unattended run bounded.
//
// Like most examples here, it runs against the fake claude of the
// headlesstest package: fakeClaude, a small helper in example_test.go,
// starts one with headlesstest.New and returns a Client for it. Real code
// uses headless.New() or the zero [Client], which run "claude" from the
// PATH.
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

// This example streams a one-shot run with [Client.Query] and switches on
// the concrete [Message] types: the [*SystemInit] that opens the turn,
// each [*AssistantMessage], and the [*Result] that ends it. Breaking out
// of the loop early stops claude gracefully.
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

// This example keeps one claude process for several turns with
// [Client.Start]. [Session.Ask] sends a prompt and waits for its result;
// [Session.SetModel] is a control request that switches the model for the
// turns that follow. Close the session when done.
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

// This example prints the command line that Run, Query and Start would
// use, without running anything: useful for logs, for checking which flags
// options produce, or for starting claude some other way. Callbacks,
// hooks and agents travel in the initialize request, so they do not
// appear here.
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

// This example reads the CLI version with [Client.Version] and shows what
// [WithMinVersion] does with a CLI that is too old: Run fails with a
// [*VersionError] before starting a session. The fake reports version
// 2.1.200 here.
func ExampleClient_Version() {
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Version("2.1.200 (Claude Code)"),
		headlesstest.Serve(),
	})
	defer done()
	ctx := context.Background()

	v, err := client.Version(ctx)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println("claude", v)

	need, err := headless.ParseVersion(headless.MinimumVersion)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_, err = client.Run(ctx, "hello", headless.WithMinVersion(need))
	if ve, ok := errors.AsType[*headless.VersionError](err); ok {
		fmt.Println("have", ve.Have, "need", ve.Need)
	}
	// Output:
	// claude 2.1.200
	// have 2.1.200 need 2.1.259
}

// This example handles a run that stopped at a limit. When the result is
// an error, Run returns both the [*Result] (with its cost and session ID)
// and a [*ResultError] whose Subtype says why, here
// [ResultErrorMaxTurns].
func ExampleResultError() {
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(
			headlesstest.Init(headlesstest.SessionID),
			headlesstest.ErrorResult(headless.ResultErrorMaxTurns, "Reached maximum number of turns (3)"),
		),
		headlesstest.WaitEOF(),
	})
	defer done()

	res, err := client.Run(context.Background(), "Refactor the package", headless.WithMaxTurns(3))
	if re, ok := errors.AsType[*headless.ResultError](err); ok {
		fmt.Println(re.Subtype)
		fmt.Println(err)
		fmt.Println("cost:", res.TotalCostUSD)
	}
	// Output:
	// error_max_turns
	// headless: error result: Reached maximum number of turns (3)
	// cost: 0.001
}

// This example shows the [*ExitError] of a claude that refused to start:
// the CLI exits with status 1 and an "unknown option" message, which
// matches [ErrUnsupportedFlag]. The usual cause is a CLI older than an
// option needs.
func ExampleExitError() {
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Stderr("error: unknown option '--frobnicate'\n"),
		headlesstest.Exit(1),
	})
	defer done()

	_, err := client.Run(context.Background(), "hello", headless.WithArgs("--frobnicate"))
	if ee, ok := errors.AsType[*headless.ExitError](err); ok {
		fmt.Println("status", ee.Code)
	}
	fmt.Println(errors.Is(err, headless.ErrUnsupportedFlag))
	fmt.Println(err)
	// Output:
	// status 1
	// true
	// headless: claude exited with status 1: error: unknown option '--frobnicate'
}

// This example sends a prompt with [Session.SendText] and reads the
// messages of the turn it starts with [Session.Turn], which stops after
// the turn's [*Result]. [Session.SessionID] is known once the first turn
// has started.
func ExampleSession_Turn() {
	client, done := fakeClaude(headlesstest.Script{headlesstest.Serve()})
	defer done()
	ctx := context.Background()

	s, err := client.Start(ctx)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = s.Close() }()

	if _, err := s.SendText(ctx, "List the steps"); err != nil {
		fmt.Println("error:", err)
		return
	}
	for m, err := range s.Turn(ctx) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		switch m := m.(type) {
		case *headless.AssistantMessage:
			fmt.Println("assistant:", m.Text())
		case *headless.Result:
			fmt.Println("result:", m.Result)
		}
	}
	fmt.Println("session", s.SessionID())
	// Output:
	// assistant: echo: List the steps
	// result: echo: List the steps
	// session 11111111-2222-4333-8444-555555555555
}

// This example reads a turn of a long-lived session with
// [Session.ReadTurn]: the time to the first streamed text, the text, the
// thinking and the cost of the turn alone. Pass [WithClock] in tests to
// get exact timings.
func ExampleSession_ReadTurn() {
	delta := `{"type":"stream_event","session_id":"s","parent_tool_use_id":null,"event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}}`
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(delta, headlesstest.Assistant("Hi there"), headlesstest.Result("Hi there")),
		headlesstest.WaitEOF(),
	})
	defer done()
	ctx := context.Background()

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { now = now.Add(250 * time.Millisecond); return now }
	s, err := client.Start(ctx, headless.WithPartialMessages(), headless.WithClock(clock))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = s.Close() }()

	if _, err := s.SendText(ctx, "Say hi"); err != nil {
		fmt.Println("error:", err)
		return
	}
	turn, err := s.ReadTurn(ctx)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println("text:", turn.Text)
	fmt.Println("first text after", turn.Stats.FirstText, "turn took", turn.Stats.Total)
	fmt.Printf("turn cost: $%.3f\n", turn.Result.TurnCostUSD)
	// Output:
	// text: Hi there
	// first text after 250ms turn took 500ms
	// turn cost: $0.001
}

// This example stops a running turn with [Session.Interrupt] as soon as
// the first assistant message arrives. Control requests can be sent from
// inside the message loop: their answers do not wait for the loop. The
// turn still ends with a result, which the loop reads as usual.
func ExampleSession_Interrupt() {
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(headlesstest.SessionID), headlesstest.Assistant("Reading every file...")),
		headlesstest.Expect("control_request:interrupt"),
		headlesstest.Respond(`{}`),
		headlesstest.Emit(headlesstest.Result("Stopped early.")),
		headlesstest.WaitEOF(),
	})
	defer done()
	ctx := context.Background()

	s, err := client.Start(ctx)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = s.Close() }()

	if _, err := s.SendText(ctx, "Audit the whole repository"); err != nil {
		fmt.Println("error:", err)
		return
	}
	for m, err := range s.Turn(ctx) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		switch m := m.(type) {
		case *headless.AssistantMessage:
			fmt.Println("assistant:", m.Text())
			if _, err := s.Interrupt(ctx, false); err != nil {
				fmt.Println("error:", err)
				return
			}
			fmt.Println("interrupted")
		case *headless.Result:
			fmt.Println("result:", m.Result)
		}
	}
	// Output:
	// assistant: Reading every file...
	// interrupted
	// result: Stopped early.
}

// This example declares an external MCP server with [WithMCPServers] and
// asks the running session for the state of its servers with
// [Session.MCPStatus]. Each entry keeps the CLI's full answer in Raw.
func ExampleSession_MCPStatus() {
	client, done := fakeClaude(headlesstest.Script{headlesstest.Serve()})
	defer done()
	ctx := context.Background()

	s, err := client.Start(ctx, headless.WithMCPServers(map[string]headless.MCPServer{
		"docs": {Command: "docs-mcp", Args: []string{"--stdio"}},
	}))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = s.Close() }()

	servers, err := s.MCPStatus(ctx)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	for _, srv := range servers {
		fmt.Println(srv.Name, srv.Status)
	}
	// Output:
	// docs connected
}

// This example answers permission prompts in Go with
// [WithPermissionHandler]: it reads the tool's input and denies commands
// that delete files. Claude sees the denial message and carries on. Rules
// such as [WithAllowedTools] decide first; the handler sees only calls
// that would otherwise prompt.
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

// This example runs a Go function as a PreToolUse hook with [WithHook].
// The matcher "Write|Edit" limits it to those tools, and the
// event-specific output denies writing to .env.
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

// This example runs claude with the files and flags that a claude/settings
// Profile renders. Profile.Render returns a Bundle whose Launch holds
// the flags, the variables (credential included) and the inherited
// variables to remove; [WithLaunch] applies all of it. Here a Launch is
// written by hand instead of rendered, so that the output is fixed. The
// credential reaches claude through its environment only, never the
// command line. Write or upload Bundle.Config first, as the settings
// profile guide shows.
func ExampleWithLaunch() {
	launch := settings.Launch{
		Args:      []string{"--strict-mcp-config", "--add-dir", "/srv/shared"},
		Env:       map[string]string{"CLAUDE_CONFIG_DIR": "/srv/agents/review/claude"},
		SecretEnv: map[string]string{"ANTHROPIC_API_KEY": "sk-example"},
		Unset:     []string{"ANTHROPIC_BASE_URL"},
	}
	cmd, err := headless.New().Command(headless.WithModel("haiku"), headless.WithLaunch(launch))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(strings.Join(cmd.Args, " "))
	fmt.Println("unset:", cmd.Unset)
	fmt.Println("secret on the command line:", strings.Contains(cmd.String(), "sk-example"))
	// Output:
	// -p --output-format stream-json --input-format stream-json --verbose --model=haiku --strict-mcp-config --add-dir /srv/shared
	// unset: [CLAUDECODE ANTHROPIC_BASE_URL]
	// secret on the command line: false
}

// This example serves an MCP server from this process with
// [WithSDKMCPServer]. The handler receives raw JSON-RPC messages and
// returns the responses; here it answers tools/list with no tools. Claude
// sees the server's tools as mcp__clock__<tool>.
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

// This example asks for an answer that matches a JSON Schema with
// [WithJSONSchema] and decodes Result.StructuredOutput, which holds the
// matching JSON.
func ExampleWithJSONSchema() {
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(
			headlesstest.Init(headlesstest.SessionID),
			`{"type":"result","subtype":"success","is_error":false,"result":"","structured_output":{"name":"blue","hex":"#0000ff"},"num_turns":1,"total_cost_usd":0.001,"session_id":"`+headlesstest.SessionID+`"}`,
		),
		headlesstest.WaitEOF(),
	})
	defer done()

	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"hex":{"type":"string"}},"required":["name","hex"]}`)
	res, err := client.Run(context.Background(), "Name a color", headless.WithJSONSchema(schema))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	var color struct {
		Name string `json:"name"`
		Hex  string `json:"hex"`
	}
	if err := json.Unmarshal(res.StructuredOutput, &color); err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(color.Name, color.Hex)
	// Output:
	// blue #0000ff
}

// This example prints text as the model writes it: with
// [WithPartialMessages] the CLI sends [*StreamEvent] messages, and
// [StreamEvent.TextDelta] returns the text of each text delta. The
// complete [*AssistantMessage] still follows.
func ExampleWithPartialMessages() {
	delta := func(text string) string {
		return `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text + `"}},"session_id":"` + headlesstest.SessionID + `"}`
	}
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(
			headlesstest.Init(headlesstest.SessionID),
			delta("Hel"), delta("lo, "), delta("world"),
			headlesstest.Assistant("Hello, world"),
			headlesstest.Result("Hello, world"),
		),
		headlesstest.WaitEOF(),
	})
	defer done()

	for m, err := range client.Query(context.Background(), "greet", headless.WithPartialMessages()) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		switch m := m.(type) {
		case *headless.StreamEvent:
			if text, ok := m.TextDelta(); ok {
				fmt.Print(text)
			}
		case *headless.AssistantMessage:
			fmt.Println()
			fmt.Println("complete:", m.Text())
		}
	}
	// Output:
	// Hello, world
	// complete: Hello, world
}

// This example resumes a conversation with [WithResume] and the session ID
// of an earlier result. When the CLI starts a different session than the
// one asked for, as it does for an ID it does not know, the run fails with
// [ErrResumeFailed] instead of silently starting over.
func ExampleWithResume() {
	client, done := fakeClaude(headlesstest.Script{headlesstest.Serve()})
	defer done()
	ctx := context.Background()

	first, err := client.Run(ctx, "Plan the migration")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	next, err := client.Run(ctx, "Now do step 1", headless.WithResume(first.SessionID))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(next.Result, "in", next.SessionID)

	_, err = client.Run(ctx, "Continue", headless.WithResume(headless.NewSessionID()))
	fmt.Println(errors.Is(err, headless.ErrResumeFailed))
	// Output:
	// echo: Now do step 1 in 11111111-2222-4333-8444-555555555555
	// true
}

// This example gives claude a configuration directory and a workspace
// from Go file systems: [WithConfigFS] copies one and points
// CLAUDE_CONFIG_DIR at it, [WithFiles] copies the other, and with empty
// targets both go to a temporary directory that is removed when claude
// exits. claude runs in the workspace. The same works on remote hosts
// ([WithHost]).
//
// The fake records each run, so the example can show where claude ran.
func ExampleWithFiles() {
	fake, err := headlesstest.New(headlesstest.Script{headlesstest.Serve()})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = fake.Close() }()
	client := headless.New(headless.WithBinary(fake.Path()))

	config := fstest.MapFS{
		"CLAUDE.md":     {Data: []byte("Answer in one sentence.\n")},
		"settings.json": {Data: []byte(`{"permissions":{"allow":["Read"]}}`)},
	}
	workspace := fstest.MapFS{
		"main.go": {Data: []byte("package main\n\nfunc main() {}\n")},
	}
	_, err = client.Run(context.Background(), "Review main.go",
		headless.WithConfigFS(config, ""),
		headless.WithFiles("", workspace),
		headless.WithSettingSources(headless.SourceUser),
	)
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	calls, err := fake.Calls()
	if err != nil || len(calls) != 1 {
		fmt.Println("error:", err)
		return
	}
	configDir, _ := calls[0].Getenv("CLAUDE_CONFIG_DIR")
	fmt.Println("config:", path.Base(configDir))
	fmt.Println("working directory:", path.Base(calls[0].Dir))
	// Output:
	// config: config
	// working directory: files
}

// This example runs claude on another machine over SSH: [WithHost] takes
// any hostexec Host, and the API key travels in the environment, never on
// a command line. It needs a reachable host with claude installed, so it
// is compiled but not run.
//
//nolint:testableexamples // needs an SSH host with claude installed.
func ExampleWithHost() {
	ctx := context.Background()

	h, err := hostexec.SSH("build.example.com")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = h.Close() }()

	client := headless.New(
		headless.WithHost(h),
		headless.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")),
		headless.WithDir("/srv/project"),
	)
	res, err := client.Run(ctx, "Run the tests and summarize the failures",
		headless.WithAllowedTools("Read", "Bash(go test *)"),
		headless.WithMaxTurns(10),
	)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(res.Result)
}

// This example runs claude in a throwaway Docker container that
// hostexec.StartContainer starts and Host.Close removes. The image must
// contain claude; the one named here is a placeholder. It is compiled but
// not run.
//
//nolint:testableexamples // needs Docker and an image with claude installed.
func ExampleWithHost_docker() {
	ctx := context.Background()

	h, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, "registry.example.com/claude-runner:latest")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = h.Close() }()

	client := headless.New(
		headless.WithHost(h),
		headless.WithOAuthToken(os.Getenv("CLAUDE_CODE_OAUTH_TOKEN")),
		headless.WithPermissionMode(headless.PermissionBypass), // the container is the sandbox
	)
	res, err := client.Run(ctx, "Create a hello world program in Go and run it")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(res.Result)
}

// This example decodes one line of stream-json output on its own with
// [Decode], for example from a transcript saved earlier, and reads the
// text and tool calls of the [*AssistantMessage].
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

// This example parses the output of "claude --version" with
// [ParseVersion] and compares it with [MinimumVersion].
func ExampleParseVersion() {
	v, err := headless.ParseVersion("2.1.346 (Claude Code)")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	minimum, err := headless.ParseVersion(headless.MinimumVersion)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(v, v.Compare(minimum) >= 0)
	// Output:
	// 2.1.346 true
}
