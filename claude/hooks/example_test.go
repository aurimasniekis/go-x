package hooks_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/aurimasniekis/go-x/claude/hooks"
	"github.com/aurimasniekis/go-x/claude/settings"
)

// Serve a permission hook in process and drive the command side with the
// same functions the host's subcommand calls. Over a real socket the only
// difference is the Env, which EnvFromOS reads from the child's
// environment.
func Example() {
	srv := &hooks.Server{}
	srv.OnHook(hooks.HookPermissionRequest, func(_ context.Context, session string, in hooks.HookInput) (hooks.HookOutput, error) {
		if in.ToolName == "Bash" {
			return hooks.DenyPermission("no shell in " + session), nil
		}
		return hooks.AllowPermission(), nil
	})

	reg, err := srv.Register("demo")
	if err != nil {
		panic(err)
	}
	env := hooks.Env{
		Network: "pipe", Address: "-", Token: reg.Token,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			client, server := net.Pipe()
			go srv.ServeConn(context.WithoutCancel(ctx), server) // the dial ctx ends once connected
			return client, nil
		},
	}

	for _, tool := range []string{"Bash", "Read"} {
		in := fmt.Sprintf(`{"hook_event_name":"PermissionRequest","tool_name":%q}`, tool)
		var out bytes.Buffer
		if err := hooks.RunHook(context.Background(), env, strings.NewReader(in), &out); err != nil {
			panic(err)
		}
		fmt.Print(out.String())
	}
	// Output:
	// {"hookSpecificOutput":{"decision":{"behavior":"deny","message":"no shell in demo"},"hookEventName":"PermissionRequest"}}
	// {"hookSpecificOutput":{"decision":{"behavior":"allow"},"hookEventName":"PermissionRequest"}}
}

// Registration.Settings returns the Claude Code configuration that routes
// hooks, the status line and MCP servers to the host's binary.
func ExampleRegistration_Settings() {
	srv := &hooks.Server{Network: "unix", Address: "/run/app/hooks.sock"}
	srv.OnHook(hooks.HookStop, func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		return hooks.HookOutput{}, nil
	})
	srv.OnStatusLine(func(context.Context, string, hooks.StatusSnapshot) string { return "" })

	reg, _ := srv.Register("demo")
	st, _, err := reg.Settings("/usr/local/bin/app", "claude")
	if err != nil {
		panic(err)
	}
	fmt.Println(st.Hooks[settings.HookStop][0].Hooks[0].Command)
	fmt.Println(st.StatusLine.Command)
	// Output:
	// /usr/local/bin/app claude hook
	// /usr/local/bin/app claude statusline
}

// SanitizeStatus keeps an allowlist of the status line input.
func ExampleSanitizeStatus() {
	snap, ok := hooks.SanitizeStatus([]byte(`{"session_id":"s1","transcript_path":"/private","model":{"display_name":"Model"},"context_window":{"used_percentage":12.5}}`))
	fmt.Println(ok, snap.SessionID, snap.Model, snap.ContextUsedPercent)
	// Output: true s1 Model 12.5
}

// SanitizeStopFailure reduces a StopFailure hook input to its error kind.
func ExampleSanitizeStopFailure() {
	f, ok := hooks.SanitizeStopFailure([]byte(`{"hook_event_name":"StopFailure","session_id":"s1","error":"rate_limit"}`))
	fmt.Println(ok, f.Error)
	// Output: true rate_limit
}

// echoMCP is a one-method MCP server for the RelayMCP example.
type echoMCP struct{}

func (echoMCP) NewMCPSession(context.Context, hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	return echoMCP{}, nil
}

func (echoMCP) HandleMCP(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`), nil
}

// RelayMCP relays for any stdio MCP client, not only Claude Code: a Codex
// configuration, an editor or a plain script that speaks newline-delimited
// JSON-RPC on stdin and stdout works the same way. Here the "client" is a
// string holding one tools/list request.
func ExampleRelayMCP() {
	srv := &hooks.Server{}
	srv.OnMCP("tools", echoMCP{})
	reg, err := srv.Register("demo")
	if err != nil {
		panic(err)
	}
	env := hooks.Env{
		Network: "pipe", Address: "-", Token: reg.Token,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			client, server := net.Pipe()
			go srv.ServeConn(context.WithoutCancel(ctx), server)
			return client, nil
		},
	}

	// The client keeps stdin open until it has its answer, as real clients do.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := hooks.RelayMCP(context.Background(), env, "tools", inR, outW)
		_ = outW.Close()
		done <- err
	}()
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	reply, _ := bufio.NewReader(outR).ReadString('\n')
	_ = inW.Close()
	if err := <-done; err != nil {
		panic(err)
	}
	fmt.Print(reply)
	// Output:
	// {"jsonrpc":"2.0","id":1,"result":{"tools":[]}}
}

// sessionMCP answers every request with the registered session it serves.
type sessionMCP struct{ session string }

func (sessionMCP) NewMCPSession(ctx context.Context, _ hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	session, _ := hooks.SessionFromContext(ctx)
	return sessionMCP{session: session}, nil
}

func (m sessionMCP) HandleMCP(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":"` + m.session + `"}`), nil
}

// A factory learns which registered session opened the connection with
// SessionFromContext, so it can serve per-session tools.
func ExampleSessionFromContext() {
	srv := &hooks.Server{}
	srv.OnMCP("tools", sessionMCP{})
	reg, err := srv.Register("session-a")
	if err != nil {
		panic(err)
	}
	env := hooks.Env{
		Network: "pipe", Address: "-", Token: reg.Token,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			client, server := net.Pipe()
			go srv.ServeConn(context.WithoutCancel(ctx), server)
			return client, nil
		},
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := hooks.RelayMCP(context.Background(), env, "tools", inR, outW)
		_ = outW.Close()
		done <- err
	}()
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"whoami"}`+"\n")
	reply, _ := bufio.NewReader(outR).ReadString('\n')
	_ = inW.Close()
	if err := <-done; err != nil {
		panic(err)
	}
	fmt.Print(reply)
	// Output:
	// {"jsonrpc":"2.0","id":1,"result":"session-a"}
}

func ExampleAllowPermissionWith() {
	out := hooks.AllowPermissionWith(nil, hooks.AllowRules(hooks.PermissionRule{ToolName: "Bash", RuleContent: "go test:*"}))
	b, _ := json.Marshal(out)
	fmt.Println(string(b))
	// Output:
	// {"hookSpecificOutput":{"decision":{"behavior":"allow","updatedPermissions":[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"go test:*"}],"behavior":"allow","destination":"session"}]},"hookEventName":"PermissionRequest"}}
}
