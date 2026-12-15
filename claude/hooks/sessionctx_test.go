package hooks_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

// whoFactory records the session in the ctx of NewMCPSession and answers
// requests with the session in the ctx of HandleMCP.
type whoFactory struct{ created chan string }

func (f whoFactory) NewMCPSession(ctx context.Context, _ hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	s, ok := hooks.SessionFromContext(ctx)
	if !ok {
		s = "<none>"
	}
	f.created <- s
	return f, nil
}

func (whoFactory) HandleMCP(ctx context.Context, m json.RawMessage) (json.RawMessage, error) {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(m, &req)
	if len(req.ID) == 0 {
		return nil, nil
	}
	s, _ := hooks.SessionFromContext(ctx)
	return json.RawMessage(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":"` + s + `"}`), nil
}

func TestSessionFromContext(t *testing.T) {
	t.Parallel()
	if s, ok := hooks.SessionFromContext(t.Context()); ok || s != "" {
		t.Errorf("plain ctx = %q, %v", s, ok)
	}
	srv := &hooks.Server{}
	f := whoFactory{created: make(chan string, 2)}
	srv.OnMCP("tools", f)
	for _, name := range []string{"alpha", "beta"} {
		env := session(t, srv, name)
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		done := make(chan error, 1)
		go func() {
			err := hooks.RelayMCP(t.Context(), env, "tools", inR, outW)
			_ = outW.Close()
			done <- err
		}()
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"who"}`+"\n")
		reply, err := bufio.NewReader(outR).ReadString('\n')
		if err != nil {
			t.Fatalf("%s: read: %v", name, err)
		}
		_ = inW.Close()
		if err := <-done; err != nil {
			t.Errorf("%s: relay: %v", name, err)
		}
		if !strings.Contains(reply, `"result":"`+name+`"`) {
			t.Errorf("%s: HandleMCP saw %q", name, reply)
		}
		if got := <-f.created; got != name {
			t.Errorf("%s: NewMCPSession saw %q", name, got)
		}
	}
}
