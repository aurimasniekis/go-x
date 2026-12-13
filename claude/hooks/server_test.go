package hooks_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

const waitFor = 5 * time.Second

// serve runs ServeConn on one end of a pipe and returns the client end and
// a channel closed when ServeConn returns.
func serve(t *testing.T, s *hooks.Server) (net.Conn, <-chan struct{}) {
	t.Helper()
	cl, sv := net.Pipe()
	done := make(chan struct{})
	go func() { s.ServeConn(t.Context(), sv); close(done) }()
	t.Cleanup(func() { _ = cl.Close() })
	return cl, done
}

func waitClosed(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(waitFor):
		t.Fatalf("%s: not finished in %v", what, waitFor)
	}
}

func TestHookContextEndsWhenClientGoesAway(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	started := make(chan struct{})
	ended := make(chan struct{})
	s.OnHook(hooks.HookPermissionRequest, func(ctx context.Context, _ string, _ hooks.HookInput) (hooks.HookOutput, error) {
		close(started)
		<-ctx.Done()
		close(ended)
		return hooks.HookOutput{}, ctx.Err()
	})
	env := session(t, s, "s")
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() { errc <- hooks.RunHook(ctx, env, strings.NewReader(permissionInput), io.Discard) }()
	<-started
	cancel() // Claude killed the command
	select {
	case <-ended:
	case <-time.After(waitFor):
		t.Fatal("hook ctx still live after the client went away")
	}
	t.Logf("RunHook: %v", <-errc) // the canceled context
}

func TestMCPConnectionEndsWhenClientGoesAway(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	entered := make(chan struct{})
	s.OnMCP("slow", blockingFactory{entered: entered})
	reg, _ := s.Register("m")
	cl, done := serve(t, s)
	r := bufio.NewReader(cl)
	handshake(t, cl, r, reg.Token, "slow")
	_, _ = io.WriteString(cl, `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`+"\n")
	<-entered
	_ = cl.Close()
	waitClosed(t, done, "ServeConn after client close")
}

// blockingFactory's handler blocks tools/call until its ctx ends.
type blockingFactory struct{ entered chan struct{} }

func (f blockingFactory) NewMCPSession(context.Context, hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	return f, nil
}

func (f blockingFactory) HandleMCP(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
	close(f.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

// handshake sends the MCP request header and reads the acceptance.
func handshake(t *testing.T, c net.Conn, r *bufio.Reader, token, name string) {
	t.Helper()
	hdr, _ := json.Marshal(map[string]string{"token": token, "kind": "mcp", "name": name})
	if _, err := c.Write(append(hdr, '\n')); err != nil {
		t.Fatal(err)
	}
	line, err := r.ReadString('\n')
	if err != nil || !strings.Contains(line, `"ok":true`) {
		t.Fatalf("handshake = %q, %v", line, err)
	}
}

func TestPreAuthLimits(t *testing.T) {
	t.Parallel()
	t.Run("idle connection times out", func(t *testing.T) {
		t.Parallel()
		_, done := serve(t, &hooks.Server{ReadTimeout: 20 * time.Millisecond})
		waitClosed(t, done, "idle connection")
	})
	t.Run("oversized header is dropped", func(t *testing.T) {
		t.Parallel()
		cl, done := serve(t, &hooks.Server{})
		go func() { _, _ = cl.Write([]byte(strings.Repeat("a", 64<<10))) }()
		waitClosed(t, done, "oversized header")
	})
	t.Run("too many unauthenticated connections", func(t *testing.T) {
		t.Parallel()
		s := &hooks.Server{MaxPending: 1}
		_, first := serve(t, s)
		time.Sleep(10 * time.Millisecond) // let the first connection claim its slot
		_, second := serve(t, s)
		waitClosed(t, second, "second connection")
		select {
		case <-first:
			t.Fatal("first connection was closed")
		default:
		}
	})
	t.Run("authenticated connections free their slot", func(t *testing.T) {
		t.Parallel()
		s := &hooks.Server{MaxPending: 1}
		env := session(t, s, "a")
		for range 3 {
			if err := hooks.RunHook(t.Context(), env, strings.NewReader(`{"hook_event_name":"Stop"}`), io.Discard); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestUnregisterClosesLiveConnections(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnMCP("tools", &echoFactory{})
	reg, _ := s.Register("live")
	env := pipeEnv(t, s, reg.Token)
	inR, inW := io.Pipe()
	defer func() { _ = inW.Close() }()
	outR, outW := io.Pipe()
	errc := make(chan error, 1)
	go func() { errc <- hooks.RelayMCP(t.Context(), env, "tools", inR, outW) }()
	lines := bufio.NewReader(outR)
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	if l, err := lines.ReadString('\n'); err != nil || !strings.Contains(l, "ping") {
		t.Fatalf("first reply = %q, %v", l, err)
	}
	s.Unregister("live")
	select {
	case err := <-errc:
		t.Logf("relay ended: %v", err)
	case <-time.After(waitFor):
		t.Fatal("relay still running after Unregister")
	}
}

// orderFactory records the order in which methods are handled.
type orderFactory struct {
	mu  sync.Mutex
	log []string
}

func (f *orderFactory) NewMCPSession(context.Context, hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	return f, nil
}

func (f *orderFactory) HandleMCP(_ context.Context, m json.RawMessage) (json.RawMessage, error) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.Unmarshal(m, &req)
	if req.Method == "initialize" {
		time.Sleep(20 * time.Millisecond) // a slow initialize must still finish first
	}
	f.mu.Lock()
	f.log = append(f.log, req.Method)
	f.mu.Unlock()
	if len(req.ID) == 0 {
		return nil, nil
	}
	return json.RawMessage(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{}}`), nil
}

func TestMCPKeepsPipelinedOrder(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	f := &orderFactory{}
	s.OnMCP("tools", f)
	reg, _ := s.Register("o")
	cl, done := serve(t, s)
	r := bufio.NewReader(cl)
	handshake(t, cl, r, reg.Token, "tools")
	_, _ = io.WriteString(cl, `{"jsonrpc":"2.0","id":1,"method":"initialize"}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
`)
	for range 2 {
		if _, err := r.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	_ = cl.Close()
	waitClosed(t, done, "ServeConn")
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := strings.Join(f.log, ","); got != "initialize,notifications/initialized,tools/list" {
		t.Errorf("handled order = %s", got)
	}
}

// awaitFactory's handler answers a tools/call only after the client has
// sent a JSON-RPC response with a matching id, as a handler waiting for
// an elicitation would.
type awaitFactory struct {
	mu      sync.Mutex
	waiters map[string]chan struct{}
}

func (f *awaitFactory) NewMCPSession(context.Context, hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	return f, nil
}

func (f *awaitFactory) waiter(id string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.waiters == nil {
		f.waiters = map[string]chan struct{}{}
	}
	if f.waiters[id] == nil {
		f.waiters[id] = make(chan struct{})
	}
	return f.waiters[id]
}

func (f *awaitFactory) HandleMCP(ctx context.Context, m json.RawMessage) (json.RawMessage, error) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.Unmarshal(m, &msg)
	if msg.Method == "" { // a response: release the matching waiter
		close(f.waiter(string(msg.ID)))
		return nil, nil
	}
	select {
	case <-f.waiter(string(msg.ID) + "0"):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return json.RawMessage(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"result":{}}`), nil
}

func TestMCPResponsesDoNotNeedSlots(t *testing.T) {
	t.Parallel()
	const n = 40 // more than the per-connection handler limit
	s := &hooks.Server{}
	s.OnMCP("tools", &awaitFactory{})
	reg, _ := s.Register("w")
	cl, done := serve(t, s)
	r := bufio.NewReader(cl)
	handshake(t, cl, r, reg.Token, "tools")
	go func() {
		// All slots fill with waiting handlers; the responses that free
		// them must still be read. The handler of request i waits for
		// response id i0.
		const limit = 32
		for i := 1; i <= limit; i++ {
			_, _ = fmt.Fprintf(cl, `{"jsonrpc":"2.0","id":%d,"method":"tools/call"}`+"\n", i)
		}
		for i := 1; i <= n; i++ {
			if i > limit {
				_, _ = fmt.Fprintf(cl, `{"jsonrpc":"2.0","id":%d,"method":"tools/call"}`+"\n", i)
			}
			_, _ = fmt.Fprintf(cl, `{"jsonrpc":"2.0","id":%d0,"result":{}}`+"\n", i)
		}
	}()
	_ = cl.SetReadDeadline(time.Now().Add(waitFor))
	for range n {
		if _, err := r.ReadString('\n'); err != nil {
			t.Fatalf("handlers did not all complete: %v", err)
		}
	}
	_ = cl.Close()
	waitClosed(t, done, "ServeConn")
}

func TestHookTimeoutDeniesPermission(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{PermissionTimeout: 20 * time.Millisecond}
	s.OnHook(hooks.HookPermissionRequest, func(ctx context.Context, _ string, _ hooks.HookInput) (hooks.HookOutput, error) {
		<-ctx.Done()
		return hooks.AllowPermission(), ctx.Err()
	})
	env := session(t, s, "p")
	var out strings.Builder
	if err := hooks.RunHook(t.Context(), env, strings.NewReader(permissionInput), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"behavior":"deny"`) {
		t.Errorf("stdout = %q, want a deny", out.String())
	}
}

func TestHookPayloadWithNewlines(t *testing.T) {
	t.Parallel()
	// A payload with newlines is compacted onto one line by the client.
	s := &hooks.Server{}
	got := make(chan string, 1)
	s.OnHook(hooks.HookStop, func(_ context.Context, _ string, in hooks.HookInput) (hooks.HookOutput, error) {
		got <- in.SessionID
		return hooks.HookOutput{}, nil
	})
	env := session(t, s, "n")
	if err := hooks.RunHook(t.Context(), env, strings.NewReader("{\n \"hook_event_name\": \"Stop\",\n \"session_id\": \"c9\"\n}"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if g := <-got; g != "c9" {
		t.Errorf("session_id = %q", g)
	}
}

func FuzzServeConn(f *testing.F) {
	f.Add([]byte(`{"token":"x","kind":"hook"}` + "\n"))
	f.Add([]byte("\n"))
	f.Add([]byte(strings.Repeat("{", 5000)))
	f.Fuzz(func(t *testing.T, data []byte) {
		s := &hooks.Server{ReadTimeout: 50 * time.Millisecond}
		cl, sv := net.Pipe()
		done := make(chan struct{})
		go func() { s.ServeConn(t.Context(), sv); close(done) }()
		go func() { _, _ = cl.Write(data); _ = cl.Close() }()
		go func() { _, _ = io.Copy(io.Discard, cl) }()
		select {
		case <-done:
		case <-time.After(waitFor):
			t.Fatal("ServeConn did not return")
		}
	})
}
