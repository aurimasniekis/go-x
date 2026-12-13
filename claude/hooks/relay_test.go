package hooks_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

const permissionInput = `{"hook_event_name":"PermissionRequest","session_id":"c1","tool_name":"Bash","tool_input":{"command":"ls"}}`

func TestRunHook(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnHook(hooks.HookPermissionRequest, func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		return hooks.AllowPermission(), nil
	})
	s.OnHook(hooks.HookStop, func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		return hooks.HookOutput{}, errors.New("boom")
	})
	s.OnHook(hooks.HookNotification, func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		panic("oops")
	})
	env := session(t, s, "s1")

	tests := []struct {
		name    string
		input   string
		want    string // substring of stdout
		wantErr bool
	}{
		{"allow", permissionInput, `"behavior":"allow"`, false},
		{"no handler continues", `{"hook_event_name":"SessionStart","session_id":"c1"}`, "", false},
		{"handler error is a server error", `{"hook_event_name":"Stop","session_id":"c1"}`, "", true},
		{"handler panic is a server error", `{"hook_event_name":"Notification","session_id":"c1"}`, "", true},
		{"malformed input", `not json`, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			err := hooks.RunHook(t.Context(), env, strings.NewReader(tc.input), &out)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, hooks.ErrServer) && !errors.Is(err, hooks.ErrMalformed) {
				t.Errorf("err = %v, want ErrServer or ErrMalformed", err)
			}
			if !strings.Contains(out.String(), tc.want) || (tc.want == "" && out.Len() != 0) {
				t.Errorf("stdout = %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestHookReceivesSessionAndInput(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	got := make(chan [2]string, 1)
	s.OnHook(hooks.HookPermissionRequest, func(_ context.Context, session string, in hooks.HookInput) (hooks.HookOutput, error) {
		got <- [2]string{session, in.ToolName}
		return hooks.AllowPermission(), nil
	})
	env := session(t, s, "s1")
	if err := hooks.RunHook(t.Context(), env, strings.NewReader(permissionInput), io.Discard); err != nil {
		t.Fatal(err)
	}
	if g := <-got; g != [2]string{"s1", "Bash"} {
		t.Errorf("handler saw %v", g)
	}
}

func TestPermissionFailsClosed(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnHook(hooks.HookPermissionRequest, func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		return hooks.HookOutput{}, errors.New("db down")
	})
	good := session(t, s, "s")
	badToken := pipeEnv(t, s, "wrong")
	noServer := hooks.Env{Network: "pipe", Address: "x", Token: "t", Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("refused")
	}}
	hung := hooks.Env{Network: "pipe", Address: "x", Token: "t", Dial: func(context.Context, string, string) (net.Conn, error) {
		cl, _ := net.Pipe() // nobody serves the other end
		return cl, nil
	}}
	tests := []struct {
		name    string
		env     hooks.Env
		timeout time.Duration
	}{
		{"handler error", good, 0},
		{"bad token", badToken, 0},
		{"no server", noServer, 0},
		{"empty env", hooks.Env{}, 0},
		{"timeout", hung, 50 * time.Millisecond},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			var out bytes.Buffer
			if err := hooks.RunHook(ctx, tc.env, strings.NewReader(permissionInput), &out); err != nil {
				t.Fatalf("RunHook: %v, want nil after a deny", err)
			}
			if !strings.Contains(out.String(), `"behavior":"deny"`) {
				t.Errorf("stdout = %q, want a deny", out.String())
			}
		})
	}
}

func TestRunHookFailsOpen(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	env := pipeEnv(t, s, "wrong")
	var out bytes.Buffer
	err := hooks.RunHook(t.Context(), env, strings.NewReader(`{"hook_event_name":"Stop"}`), &out)
	if !errors.Is(err, hooks.ErrUnauthorized) {
		t.Errorf("err = %v, want ErrUnauthorized", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", out.String())
	}
	err = hooks.RunHook(t.Context(), hooks.Env{}, strings.NewReader(`{}`), &out)
	if !errors.Is(err, hooks.ErrNoEnv) {
		t.Errorf("err = %v, want ErrNoEnv", err)
	}
}

func TestUnregisterRevokes(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	reg, err := s.Register("gone")
	if err != nil {
		t.Fatal(err)
	}
	env := pipeEnv(t, s, reg.Token)
	s.Unregister("gone")
	err = hooks.RunHook(t.Context(), env, strings.NewReader(`{"hook_event_name":"Stop"}`), io.Discard)
	if !errors.Is(err, hooks.ErrUnauthorized) {
		t.Errorf("err = %v, want ErrUnauthorized", err)
	}
	if _, err := s.Register(""); !errors.Is(err, hooks.ErrSession) {
		t.Errorf("empty name: %v", err)
	}
	if _, err := s.Register("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Register("a"); !errors.Is(err, hooks.ErrSession) {
		t.Errorf("duplicate: %v", err)
	}
}

func TestRunStatusLine(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	var got hooks.StatusSnapshot
	s.OnStatusLine(func(_ context.Context, session string, snap hooks.StatusSnapshot) string {
		got = snap
		return session + " " + snap.Model
	})
	env := session(t, s, "st")
	in := `{"session_id":"c1","model":{"display_name":"M"},"transcript_path":"/secret"}`

	var out bytes.Buffer
	if err := hooks.RunStatusLine(t.Context(), env, strings.NewReader(in), &out, ""); err != nil {
		t.Fatal(err)
	}
	if out.String() != "st M\n" {
		t.Errorf("stdout = %q", out.String())
	}
	if got.SessionID != "c1" {
		t.Errorf("snapshot = %+v", got)
	}

	// Wrapped: the original command's output wins, even when the server refuses.
	out.Reset()
	err := hooks.RunStatusLine(t.Context(), pipeEnv(t, s, "wrong"), strings.NewReader(in), &out, "printf wrapped")
	if out.String() != "wrapped" {
		t.Errorf("wrapped stdout = %q (err %v)", out.String(), err)
	}
	// Unwrapped with a refusing server: nothing printed, error returned.
	out.Reset()
	if err := hooks.RunStatusLine(t.Context(), pipeEnv(t, s, "wrong"), strings.NewReader(in), &out, ""); err == nil || out.Len() != 0 {
		t.Errorf("err = %v, stdout = %q", err, out.String())
	}
}

// echoFactory is an MCP factory whose handler echoes requests.
type echoFactory struct{ send hooks.MCPSendFunc }

func (f *echoFactory) NewMCPSession(_ context.Context, send hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	f.send = send
	return f, nil
}

func (*echoFactory) HandleMCP(_ context.Context, m json.RawMessage) (json.RawMessage, error) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.Unmarshal(m, &req)
	switch {
	case len(req.ID) == 0:
		return nil, nil
	case req.Method == "fail":
		return nil, errors.New("nope")
	}
	return json.RawMessage(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":"` + req.Method + `"}`), nil
}

func TestRelayMCP(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	f := &echoFactory{}
	s.OnMCP("tools", f)
	env := session(t, s, "m")

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	lines := bufio.NewReader(outR)
	done := make(chan error, 1)
	go func() {
		err := hooks.RelayMCP(t.Context(), env, "tools", inR, outW)
		_ = outW.Close()
		done <- err
	}()
	next := func() string {
		t.Helper()
		l, err := lines.ReadString('\n')
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return l
	}
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	if got := next(); !strings.Contains(got, `"result":"ping"`) {
		t.Errorf("ping reply = %q", got)
	}
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","method":"note"}`+"\n") // notification: no reply
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"fail"}`+"\n")
	if got := next(); !strings.Contains(got, `"nope"`) || !strings.Contains(got, `"id":2`) {
		t.Errorf("error reply = %q", got)
	}
	if err := f.send(t.Context(), json.RawMessage(`{"jsonrpc":"2.0","method":"push"}`)); err != nil {
		t.Fatal(err)
	}
	if got := next(); !strings.Contains(got, "push") {
		t.Errorf("server push = %q", got)
	}
	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("relay: %v", err)
	}

	// Unknown server and bad token are refused.
	if err := hooks.RelayMCP(t.Context(), env, "other", strings.NewReader(""), io.Discard); !errors.Is(err, hooks.ErrServer) {
		t.Errorf("unknown server: %v", err)
	}
	if err := hooks.RelayMCP(t.Context(), pipeEnv(t, s, "x"), "tools", strings.NewReader(""), io.Discard); !errors.Is(err, hooks.ErrUnauthorized) {
		t.Errorf("bad token: %v", err)
	}
}
