package mcpclient_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpclient"
)

// connect serves allow and returns an agent-side client session.
func connect(t *testing.T, p *mcpclient.Pool, allow ...string) *mcp.ClientSession {
	t.Helper()
	s, err := p.Serve(t.Context(), "o", srv("up"), allow)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	ct, st := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func firstText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("result has no content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content is %T", res.Content[0])
	}
	return tc.Text
}

func TestServeListsOnlyAllowed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cs := connect(t, e.pool(), "echo", "bad", "echo")
	var names []string
	for tool, err := range cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
		if tool.Name == "echo" && (tool.Description != "Echo text." || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Errorf("echo copied wrongly: %+v", tool)
		}
	}
	if strings.Join(names, ",") != "bad,echo" {
		t.Fatalf("tools = %v, want [bad echo]", names)
	}
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "big", Arguments: map[string]any{}})
	if err == nil && !res.IsError {
		t.Fatal("calling a tool that is not allowed succeeded")
	}
}

func TestServeForwardsThroughPool(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cs := connect(t, e.pool(), "echo", "bad")
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := firstText(t, res); res.IsError || got != "echo:hi" {
		t.Fatalf("result = %q (isError %v)", got, res.IsError)
	}
	res, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "bad"})
	if err != nil || !res.IsError {
		t.Fatalf("upstream tool error not passed on: %v %+v", err, res)
	}
	if n := e.dials.Load(); n != 1 {
		t.Errorf("dials = %d, want one shared session", n)
	}
}

func TestServeReconnectsAfterIdle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cs := connect(t, e.pool(), "echo")
	e.awaitTimers(1)
	e.clk.Advance(testIdle)
	e.awaitClosed(1)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "again"}})
	if err != nil || res.IsError {
		t.Fatalf("call after idle close: %v %+v", err, res)
	}
	if n := e.dials.Load(); n != 2 {
		t.Errorf("dials = %d, want 2", n)
	}
}

func TestServeLimitsApply(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool(mcpclient.WithMaxResult(100))
	cs := connect(t, p, "big", "reject")
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "big"})
	if err != nil || !res.IsError {
		t.Fatalf("oversized result: %v %+v", err, res)
	}
	if msg := firstText(t, res); !strings.HasPrefix(msg, "mcpclient: up: ") {
		t.Errorf("not a sanitized pool error: %q", msg)
	}
	res, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "reject"})
	if err != nil || !res.IsError {
		t.Fatalf("rejected call: %v %+v", err, res)
	}
	// Same text the pool's Call gives: the upstream's own rejection message.
	_, callErr := p.Call(t.Context(), "o", srv("up"), "reject", nil)
	if msg := firstText(t, res); callErr == nil || msg != callErr.Error() {
		t.Errorf("served text %q differs from the pool's error %v", msg, callErr)
	}
}

func TestServeErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		allow []string
		want  error
	}{
		{"empty", nil, mcpclient.ErrInvalidOption},
		{"empty name", []string{""}, mcpclient.ErrInvalidOption},
		{"missing", []string{"echo", "nope", "gone"}, mcpclient.ErrUnknownTool},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s, err := e.pool().Serve(t.Context(), "o", srv("up"), tc.allow)
			if s != nil || !errors.Is(err, tc.want) {
				t.Fatalf("Serve = %v, %v; want %v", s, err, tc.want)
			}
			if tc.name == "missing" && (!strings.Contains(err.Error(), "nope") || !strings.Contains(err.Error(), "gone") || strings.Contains(err.Error(), "echo")) {
				t.Errorf("error should name exactly the missing tools: %v", err)
			}
		})
	}
}

func TestServeUpstreamFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	boom := errors.New("dial 10.0.0.9: refused")
	e.dialErr.Store(&boom)
	_, err := e.pool().Serve(t.Context(), "o", srv("up"), []string{"echo"})
	if !errors.Is(err, mcpclient.ErrUnavailable) || strings.Contains(err.Error(), "10.0.0.9") {
		t.Fatalf("err = %v", err)
	}
}

func TestServeAfterPoolClosed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	cs := connect(t, p, "echo")
	p.Close()
	res, err := cs.CallTool(context.WithoutCancel(t.Context()), &mcp.CallToolParams{Name: "echo"})
	if err != nil || !res.IsError {
		t.Fatalf("call on closed pool: %v %+v", err, res)
	}
}
