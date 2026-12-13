package headless_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

// ask is a can_use_tool request for Bash.
const ask = `{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"},"tool_use_id":"toolu_1",` +
	`"permission_suggestions":[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"ls"}],"behavior":"allow","destination":"localSettings"}],` +
	`"decision_reason":{"type":"rule"},"title":"Claude wants to run ls"}`

// callback is the script of a one-shot run in which claude sends each
// request and reads the answer.
func callback(requests ...string) headlesstest.Script {
	s := headlesstest.Script{headlesstest.Handshake(), headlesstest.Expect("user")}
	for _, r := range requests {
		s = append(s, headlesstest.Request(r), headlesstest.Expect("control_response"))
	}
	return append(s, headlesstest.Emit(headlesstest.Result("done")), headlesstest.WaitEOF())
}

func TestPermissionHandler(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		handler headless.PermissionFunc
		want    []string // parts of the answer line
	}{
		{
			name: "allow",
			handler: func(_ context.Context, r headless.PermissionRequest) (headless.PermissionDecision, error) {
				if r.ToolName != "Bash" || r.ToolUseID != "toolu_1" || r.DecisionReason != `{"type":"rule"}` || r.Title == "" || len(r.Suggestions) != 1 || len(r.Raw) == 0 {
					return headless.PermissionDecision{}, errors.New("bad request")
				}
				return headless.Allow(nil, headless.PermissionUpdate{Type: "addRules", Rules: r.Suggestions[0].Rules, Behavior: "allow"}), nil
			},
			want: []string{`"behavior":"allow"`, `"updatedInput":{"command":"ls"}`, `"destination":"session"`, `"toolName":"Bash"`},
		},
		{
			name: "allow with new input",
			handler: func(context.Context, headless.PermissionRequest) (headless.PermissionDecision, error) {
				return headless.Allow(json.RawMessage(`{"command":"ls -a"}`)), nil
			},
			want: []string{`"updatedInput":{"command":"ls -a"}`},
		},
		{
			name: "deny",
			handler: func(context.Context, headless.PermissionRequest) (headless.PermissionDecision, error) {
				return headless.Deny(" ", true), nil
			},
			want: []string{`"behavior":"deny"`, `"message":"Permission to use Bash has been denied."`, `"interrupt":true`},
		},
		{
			name: "error",
			handler: func(context.Context, headless.PermissionRequest) (headless.PermissionDecision, error) {
				return headless.PermissionDecision{}, errors.New("policy service down")
			},
			want: []string{`"subtype":"error"`, `"error":"policy service down"`},
		},
		{
			name: "panic",
			handler: func(context.Context, headless.PermissionRequest) (headless.PermissionDecision, error) {
				panic("boom")
			},
			want: []string{`"subtype":"error"`, "callback panicked: boom"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, c := fake(t, callback(ask))
			res, err := c.Run(t.Context(), "list files", headless.WithPermissionHandler(tt.handler))
			if err != nil || res.Result != "done" {
				t.Fatalf("Run = %v, %v", res, err)
			}
			call := calls(t, f)[0]
			if !stdinHas(call, append([]string{`"request_id":"fake_1"`}, tt.want...)...) {
				t.Errorf("no answer with %q in %q", tt.want, call.Stdin)
			}
			if !slices.Contains(call.Args, "--permission-prompt-tool=stdio") {
				t.Errorf("args = %q", call.Args)
			}
			if v, _ := call.Getenv("CLAUDE_CODE_SDK_READS_SESSION_STATE"); v != "1" {
				t.Errorf("CLAUDE_CODE_SDK_READS_SESSION_STATE = %q", v)
			}
		})
	}
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	sb strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.String()
}

func TestPanicLogsStack(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	_, c := fake(t, callback(ask), headless.WithLogger(log))
	_, err := c.Run(t.Context(), "list files", headless.WithPermissionHandler(func(context.Context, headless.PermissionRequest) (headless.PermissionDecision, error) {
		panic("boom")
	}))
	if err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "callback panicked") || !strings.Contains(out, "TestPanicLogsStack") {
		t.Errorf("log lacks the panic or its stack: %s", out)
	}
}

func TestUnhandledRequests(t *testing.T) {
	t.Parallel()
	f, c := fake(t, callback(ask, `{"subtype":"hook_callback","callback_id":"hook_9"}`, `{"subtype":"future_request"}`, `{"subtype":"mcp_message","server_name":"x","message":"not an object"}`))
	if _, err := c.Run(t.Context(), "hi"); err != nil {
		t.Fatal(err)
	}
	call := calls(t, f)[0]
	for id, msg := range map[string]string{"fake_1": "no permission handler", "fake_2": `no hook \"hook_9\"`, "fake_3": `\"future_request\"`} {
		if !stdinHas(call, `"request_id":"`+id+`"`, `"subtype":"error"`, msg) {
			t.Errorf("%s: no error answer with %q in %q", id, msg, call.Stdin)
		}
	}
	if !stdinHas(call, `"request_id":"fake_4"`, `-32601`) {
		t.Errorf("unknown MCP server not answered: %q", call.Stdin)
	}
}

func TestHooks(t *testing.T) {
	t.Parallel()
	f, c := fake(t, callback(
		`{"subtype":"hook_callback","callback_id":"hook_0","tool_use_id":"toolu_7","input":{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/w","tool_name":"Bash","tool_input":{"command":"rm -rf /"}}}`,
		`{"subtype":"hook_callback","callback_id":"hook_1","input":{"hook_event_name":"Stop"}}`,
		`{"subtype":"hook_callback","callback_id":"hook_0","input":"not an object"}`,
	))
	no := false
	_, err := c.Run(t.Context(), "hi",
		headless.WithHook(headless.HookPreToolUse, "Bash", func(_ context.Context, in headless.HookInput) (headless.HookOutput, error) {
			if in.Event != headless.HookPreToolUse || in.ToolName != "Bash" || in.ToolUseID != "toolu_7" || in.CWD != "/w" {
				return headless.HookOutput{}, errors.New("bad input")
			}
			return headless.HookOutput{
				Decision:     "block",
				Reason:       "destructive",
				HookSpecific: json.RawMessage(`{"hookEventName":"PreToolUse","permissionDecision":"deny"}`),
			}, nil
		}, headless.HookTimeout(30*time.Second)),
		headless.WithHook(headless.HookStop, "", func(context.Context, headless.HookInput) (headless.HookOutput, error) {
			return headless.HookOutput{Continue: &no, StopReason: "enough"}, nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	call := calls(t, f)[0]
	checks := [][]string{
		{`"subtype":"initialize"`, `"PreToolUse":[{"hookCallbackIds":["hook_0"],"matcher":"Bash","timeout":30}]`, `"Stop":[{"hookCallbackIds":["hook_1"],"matcher":null}]`},
		{`"request_id":"fake_1"`, `"decision":"block"`, `"permissionDecision":"deny"`},
		{`"request_id":"fake_2"`, `"continue":false`, `"stopReason":"enough"`},
		{`"request_id":"fake_3"`, `"subtype":"error"`},
	}
	for _, parts := range checks {
		if !stdinHas(call, parts...) {
			t.Errorf("no input line with %q in %q", parts, call.Stdin)
		}
	}
	if _, err := c.Command(headless.WithHook(headless.HookStop, "", nil)); !errors.Is(err, headless.ErrInvalidOption) {
		t.Errorf("nil hook = %v", err)
	}
}

func TestSDKMCPServer(t *testing.T) {
	t.Parallel()
	calc := headless.MCPHandlerFunc(func(_ context.Context, msg json.RawMessage) (json.RawMessage, error) {
		var m struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(msg, &m)
		switch m.Method {
		case "tools/list":
			return json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"add"}]}}`), nil
		case "notifications/initialized":
			return nil, nil
		}
		return nil, errors.New("no such method")
	})
	f, c := fake(t, callback(
		`{"subtype":"mcp_message","server_name":"calc","message":{"jsonrpc":"2.0","id":1,"method":"tools/list"}}`,
		`{"subtype":"mcp_message","server_name":"calc","message":{"jsonrpc":"2.0","method":"notifications/initialized"}}`,
		`{"subtype":"mcp_message","server_name":"calc","message":{"jsonrpc":"2.0","id":2,"method":"bogus"}}`,
		`{"subtype":"mcp_message","server_name":"other","message":{"jsonrpc":"2.0","id":3,"method":"tools/list"}}`,
	))
	if _, err := c.Run(t.Context(), "hi", headless.WithSDKMCPServer("calc", calc)); err != nil {
		t.Fatal(err)
	}
	call := calls(t, f)[0]
	if !slices.Contains(call.Args, `{"mcpServers":{"calc":{"name":"calc","type":"sdk"}}}`) {
		t.Errorf("args = %q", call.Args)
	}
	checks := [][]string{
		{`"request_id":"fake_1"`, `"mcp_response":{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"add"}]}}`},
		{`"request_id":"fake_2"`, `"mcp_response":{"jsonrpc":"2.0","result":{}}`},
		{`"request_id":"fake_3"`, `"code":-32603`, `"id":2`, `no such method`},
		{`"request_id":"fake_4"`, `"code":-32601`, `"id":3`, `Server 'other' not found`},
	}
	for _, parts := range checks {
		if !stdinHas(call, parts...) {
			t.Errorf("no input line with %q in %q", parts, call.Stdin)
		}
	}
	if _, err := c.Command(headless.WithSDKMCPServer("", calc)); !errors.Is(err, headless.ErrInvalidOption) {
		t.Errorf("unnamed server = %v", err)
	}
	if _, err := c.Command(headless.WithPermissionHandler(func(context.Context, headless.PermissionRequest) (headless.PermissionDecision, error) {
		return headless.Allow(nil), nil
	}), headless.WithPermissionPromptTool("mcp__x__y")); !errors.Is(err, headless.ErrInvalidOption) {
		t.Errorf("handler and prompt tool = %v", err)
	}
}

func TestControlCancel(t *testing.T) {
	t.Parallel()
	f, c := fake(t, headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Request(ask),
		headlesstest.Emit(`{"type":"control_cancel_request","request_id":"fake_1"}`, headlesstest.Result("done")),
		headlesstest.WaitEOF(),
	})
	canceled := make(chan struct{})
	_, err := c.Run(t.Context(), "hi", headless.WithPermissionHandler(func(ctx context.Context, _ headless.PermissionRequest) (headless.PermissionDecision, error) {
		<-ctx.Done()
		close(canceled)
		return headless.Allow(nil), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	<-canceled
	if stdinHas(calls(t, f)[0], `"request_id":"fake_1"`) {
		t.Errorf("a canceled request was answered: %q", calls(t, f)[0].Stdin)
	}
}

// TestIdleAwareInput checks that with callbacks, input stays open after a
// result until the CLI reports idle, so background work can still ask.
func TestIdleAwareInput(t *testing.T) {
	t.Parallel()
	state := func(s string) string {
		return `{"type":"system","subtype":"session_state_changed","state":"` + s + `","sdk_host_only":true}`
	}
	f, c := fake(t, headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(state("running"), headlesstest.Result("first")),
		headlesstest.Request(ask), headlesstest.Expect("control_response:success"),
		headlesstest.Emit(headlesstest.Result("second"), state("idle")),
		headlesstest.WaitEOF(),
	})
	var results []string
	for m, err := range c.Query(t.Context(), "hi", headless.WithPermissionHandler(func(context.Context, headless.PermissionRequest) (headless.PermissionDecision, error) {
		return headless.Allow(nil), nil
	})) {
		if err != nil {
			t.Fatal(err)
		}
		switch m := m.(type) {
		case *headless.Result:
			results = append(results, m.Result)
		case *headless.SessionStateChanged:
			t.Errorf("host-only state message delivered: %s", m.Raw())
		}
	}
	if strings.Join(results, ",") != "first,second" {
		t.Fatalf("results = %q", results)
	}
	if !stdinHas(calls(t, f)[0], `"request_id":"fake_1"`, `"behavior":"allow"`) {
		t.Fatalf("background request not answered: %q", calls(t, f)[0].Stdin)
	}
}
