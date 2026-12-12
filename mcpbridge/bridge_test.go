package mcpbridge_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpbridge"
)

// The method set of claude/headless's MCPSessionFactory, spelled out: a
// Bridge must implement it without importing headless.
var _ interface {
	NewMCPSession(ctx context.Context, send func(context.Context, json.RawMessage) error) (interface {
		HandleMCP(context.Context, json.RawMessage) (json.RawMessage, error)
	}, error)
} = (*mcpbridge.Bridge)(nil)

const (
	initialize  = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"sampling":{},"roots":{}},"clientInfo":{"name":"test","version":"1"}}}`
	initialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
)

// probe sees what the test server's tools do.
type probe struct {
	started chan string // the "wait" tool started; its label
	cause   chan error  // why the "wait" tool's context ended
	release chan struct{}
}

type addIn struct {
	A int `json:"a"`
	B int `json:"b"`
}

type addOut struct {
	Sum int `json:"sum"`
}

type waitIn struct {
	Label string `json:"label,omitempty"`
}

// newServer returns a server with the test tools:
//
//   - add: adds a and b.
//   - fail: returns an error.
//   - wait: blocks until its context ends; with the label "hold", also
//     until the probe's release is closed.
//   - log: logs "hello" to the client.
//   - sample, roots, ping: send a request to the client and return its error.
func newServer(t *testing.T) (*mcp.Server, *probe) {
	t.Helper()
	p := &probe{started: make(chan string, 100), cause: make(chan error, 100), release: make(chan struct{})}
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "v1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "add"}, func(_ context.Context, _ *mcp.CallToolRequest, in addIn) (*mcp.CallToolResult, addOut, error) {
		return nil, addOut{Sum: in.A + in.B}, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "fail"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return nil, nil, errors.New("tool failed")
	})
	mcp.AddTool(s, &mcp.Tool{Name: "wait"}, func(ctx context.Context, _ *mcp.CallToolRequest, in waitIn) (*mcp.CallToolResult, any, error) {
		p.started <- in.Label
		<-ctx.Done()
		p.cause <- context.Cause(ctx)
		if in.Label == "hold" {
			<-p.release
		}
		return nil, nil, ctx.Err()
	})
	mcp.AddTool(s, &mcp.Tool{Name: "log"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return nil, nil, req.Session.Log(ctx, &mcp.LoggingMessageParams{Level: "info", Data: "hello"}) //nolint:staticcheck // deprecated, still served
	})
	clientCall := func(name string, f func(context.Context, *mcp.ServerSession) error) {
		mcp.AddTool(s, &mcp.Tool{Name: name}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			err := f(ctx, req.Session)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprint(err)}}}, nil, nil
		})
	}
	clientCall("sample", func(ctx context.Context, ss *mcp.ServerSession) error {
		_, err := ss.CreateMessage(ctx, &mcp.CreateMessageParams{MaxTokens: 10}) //nolint:staticcheck // deprecated, still served
		return err
	})
	clientCall("roots", func(ctx context.Context, ss *mcp.ServerSession) error {
		_, err := ss.ListRoots(ctx, nil) //nolint:staticcheck // deprecated, still served
		return err
	})
	clientCall("ping", func(ctx context.Context, ss *mcp.ServerSession) error {
		return ss.Ping(ctx, nil)
	})
	return s, p
}

// rpc passes msg to h and returns the response.
func rpc(t *testing.T, h mcpbridge.Handler, msg string) string {
	t.Helper()
	out, err := h.HandleMCP(t.Context(), json.RawMessage(msg))
	if err != nil {
		t.Fatalf("HandleMCP(%s): %v", msg, err)
	}
	return string(out)
}

// open returns an initialized session of b.
func open(t *testing.T, b *mcpbridge.Bridge, send mcpbridge.SendFunc) *mcpbridge.Session {
	t.Helper()
	s, err := b.NewSession(t.Context(), send)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if out := rpc(t, s, initialize); !strings.Contains(out, `"serverInfo":{"name":"test","version":"v1"}`) {
		t.Fatalf("initialize = %s", out)
	}
	if out := rpc(t, s, initialized); out != "" {
		t.Fatalf("initialized = %s", out)
	}
	return s
}

// call returns a tools/call request.
func call(id int, tool, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, tool, args)
}

func TestHandleMCP(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		msg  string
		want []string // parts of the response; none: no response
	}{
		{name: "tools/list", msg: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, want: []string{`"id":1`, `"name":"add"`, `"inputSchema":{"type":"object","properties":{"a":{"type":"integer"}`}},
		{name: "typed tool", msg: call(2, "add", `{"a":2,"b":3}`), want: []string{`"id":2`, `"structuredContent":{"sum":5}`}},
		{name: "string id", msg: `{"jsonrpc":"2.0","id":"x","method":"ping"}`, want: []string{`"id":"x"`, `"result":{}`}},
		{name: "tool error", msg: call(3, "fail", `{}`), want: []string{`"id":3`, `"isError":true`, `tool failed`}},
		{name: "invalid arguments", msg: call(4, "add", `{"a":"two"}`), want: []string{`"id":4`, `"isError":true`, `validating /properties/a`}},
		{name: "unknown tool", msg: call(5, "nope", `{}`), want: []string{`"id":5`, `nope`}},
		{name: "unknown method", msg: `{"jsonrpc":"2.0","id":6,"method":"bogus/method"}`, want: []string{`"id":6`, `"code":-32601`}},
		{name: "notification", msg: `{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`},
		{name: "unknown notification", msg: `{"jsonrpc":"2.0","method":"notifications/bogus"}`},
		{name: "response from the client", msg: `{"jsonrpc":"2.0","id":7,"result":{}}`},
		{name: "invalid JSON", msg: `{"jsonrpc":`, want: []string{`"id":null`, `"code":-32700`}},
		{name: "not JSON-RPC 2.0", msg: `{"id":8,"method":"ping"}`, want: []string{`"id":null`, `"code":-32600`}},
		{name: "invalid id", msg: `{"jsonrpc":"2.0","id":{},"method":"ping"}`, want: []string{`"id":null`, `"code":-32600`}},
		{name: "request to the client fails", msg: call(9, "sample", `{}`), want: []string{`"id":9`, `sampling/createMessage: the in-process channel carries no requests from the server to the client`}},
		{name: "roots fail", msg: call(10, "roots", `{}`), want: []string{`"id":10`, `roots/list: the in-process channel`}},
		{name: "ping fails", msg: call(11, "ping", `{}`), want: []string{`"id":11`, `ping: the in-process channel`}},
	}
	server, _ := newServer(t)
	s := open(t, mcpbridge.New(server), nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out := rpc(t, s, tt.msg)
			if len(tt.want) == 0 {
				if out != "" {
					t.Errorf("response = %s, want none", out)
				}
				return
			}
			if !json.Valid([]byte(out)) || !strings.Contains(out, `"jsonrpc":"2.0"`) {
				t.Errorf("response %s is not JSON-RPC", out)
			}
			for _, w := range tt.want {
				if !strings.Contains(out, w) {
					t.Errorf("response = %s, want %s in it", out, w)
				}
			}
		})
	}
}

func TestBeforeInitialize(t *testing.T) {
	t.Parallel()
	server, _ := newServer(t)
	s, err := mcpbridge.New(server).NewSession(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if out := rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); !strings.Contains(out, `"code":-32600`) {
		t.Errorf("tools/list before initialize = %s", out)
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()
	server, p := newServer(t)
	s := open(t, mcpbridge.New(server), nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := s.HandleMCP(ctx, json.RawMessage(call(1, "wait", `{"label":"hold"}`)))
		done <- err
	}()
	<-p.started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("HandleMCP = %v, want context.Canceled", err)
	}
	if cause := <-p.cause; !errors.Is(cause, context.Canceled) || !strings.Contains(cause.Error(), "request cancelled by the peer: context canceled") { //nolint:misspell // the SDK's message
		t.Errorf("tool's context ended with %v, want a cancellation by the peer", cause)
	}
	// The ID stays in use until the server answers.
	if out := rpc(t, s, call(1, "add", `{"a":1,"b":1}`)); !strings.Contains(out, "request ID 1 is already in use") {
		t.Errorf("reused ID before the answer: %s", out)
	}
	close(p.release)
	// The session goes on.
	if out := rpc(t, s, call(2, "add", `{"a":1,"b":1}`)); !strings.Contains(out, `"sum":2`) {
		t.Errorf("after cancel: %s", out)
	}
}

func TestDuplicateID(t *testing.T) {
	t.Parallel()
	server, p := newServer(t)
	s := open(t, mcpbridge.New(server), nil)
	done := make(chan error, 1)
	go func() {
		_, err := s.HandleMCP(t.Context(), json.RawMessage(call(7, "wait", `{}`)))
		done <- err
	}()
	<-p.started
	if out := rpc(t, s, call(7, "add", `{"a":1,"b":1}`)); !strings.Contains(out, `"code":-32600`) || !strings.Contains(out, "request ID 7 is already in use") {
		t.Errorf("duplicate ID = %s", out)
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	if err := <-done; !errors.Is(err, mcpbridge.ErrClosed) {
		t.Errorf("pending request after Close = %v, want ErrClosed", err)
	}
}

func TestNotifications(t *testing.T) {
	t.Parallel()
	setLevel := `{"jsonrpc":"2.0","id":1,"method":"logging/setLevel","params":{"level":"debug"}}`
	tests := []struct {
		name    string
		sendErr error  // returned by the SendFunc; nil SendFunc when "none"
		logged  string // in the bridge's debug log
	}{
		{name: "delivered"},
		{name: "send fails", sendErr: errors.New("gone"), logged: `notification not delivered" method=notifications/message error=gone`},
		{name: "none", logged: `dropped a notification" method=notifications/message`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []string
			var send mcpbridge.SendFunc
			if tt.name != "none" {
				send = func(_ context.Context, msg json.RawMessage) error {
					mu.Lock()
					defer mu.Unlock()
					sent = append(sent, string(msg))
					return tt.sendErr
				}
			}
			var log syncBuffer
			server, _ := newServer(t)
			b := mcpbridge.New(server, mcpbridge.WithLogger(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))))
			s := open(t, b, send)
			rpc(t, s, setLevel)
			if out := rpc(t, s, call(2, "log", `{}`)); !strings.Contains(out, `"id":2`) || strings.Contains(out, `"isError":true`) {
				t.Errorf("log tool = %s", out)
			}
			mu.Lock()
			defer mu.Unlock()
			if send != nil {
				want := `{"jsonrpc":"2.0","method":"notifications/message","params":{"data":"hello","level":"info"}}`
				if len(sent) != 1 || sent[0] != want {
					t.Errorf("sent %q, want %q", sent, want)
				}
			}
			if !strings.Contains(log.String(), tt.logged) {
				t.Errorf("log = %q, want %q in it", log.String(), tt.logged)
			}
		})
	}
}

func TestConcurrentCalls(t *testing.T) {
	t.Parallel()
	server, _ := newServer(t)
	b := mcpbridge.New(server)
	s := open(t, b, nil)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			out, err := s.HandleMCP(t.Context(), json.RawMessage(call(i+1, "add", fmt.Sprintf(`{"a":%d,"b":1000}`, i))))
			if err != nil {
				t.Error(err)
				return
			}
			if want := fmt.Sprintf(`"id":%d,"result":{"content":[{"type":"text","text":"{\"sum\":%d}"}]`, i+1, i+1000); !strings.Contains(string(out), want) {
				t.Errorf("call %d = %s, want %s in it", i, out, want)
			}
		})
		wg.Go(func() {
			if out, err := b.HandleMCP(t.Context(), json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, i))); err != nil || !strings.Contains(string(out), `"result":{}`) {
				t.Errorf("default session ping = %s, %v", out, err)
			}
		})
	}
	wg.Wait()
}

func TestClose(t *testing.T) {
	t.Parallel()
	server, p := newServer(t)
	b := mcpbridge.New(server)
	s := open(t, b, nil)
	done := make(chan error, 1)
	go func() {
		_, err := s.HandleMCP(t.Context(), json.RawMessage(call(1, "wait", `{}`)))
		done <- err
	}()
	<-p.started
	if err := s.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	if !errors.Is(<-p.cause, io.EOF) {
		t.Error("Close did not cancel the tool")
	}
	if err := <-done; !errors.Is(err, mcpbridge.ErrClosed) {
		t.Errorf("pending request = %v, want ErrClosed", err)
	}
	for _, msg := range []string{call(2, "add", `{}`), initialized, initialize} {
		if _, err := s.HandleMCP(t.Context(), json.RawMessage(msg)); !errors.Is(err, mcpbridge.ErrClosed) {
			t.Errorf("HandleMCP(%s) after Close = %v, want ErrClosed", msg, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
	// The bridge and its other sessions go on.
	if out := rpc(t, open(t, b, nil), call(3, "add", `{"a":1,"b":2}`)); !strings.Contains(out, `"sum":3`) {
		t.Errorf("new session after Close = %s", out)
	}
}

func TestBridgeClose(t *testing.T) {
	t.Parallel()
	server, _ := newServer(t)
	b := mcpbridge.New(server)
	if err := b.Close(); err != nil {
		t.Errorf("Close without a default session = %v", err)
	}
	b = mcpbridge.New(server)
	other := open(t, b, nil)
	rpc(t, b, initialize)
	if err := b.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	if err := b.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
	if _, err := b.HandleMCP(t.Context(), json.RawMessage(initialized)); !errors.Is(err, mcpbridge.ErrClosed) {
		t.Errorf("HandleMCP after Close = %v", err)
	}
	if _, err := b.NewSession(t.Context(), nil); !errors.Is(err, mcpbridge.ErrClosed) {
		t.Errorf("NewSession after Close = %v", err)
	}
	if h, err := b.NewMCPSession(t.Context(), nil); !errors.Is(err, mcpbridge.ErrClosed) || h != nil {
		t.Errorf("NewMCPSession after Close = %v, %v; want a nil Handler and ErrClosed", h, err)
	}
	if out := rpc(t, other, call(1, "add", `{"a":1,"b":2}`)); !strings.Contains(out, `"sum":3`) {
		t.Errorf("session of a closed bridge = %s", out)
	}
}

func TestReinitialize(t *testing.T) {
	t.Parallel()
	server, p := newServer(t)
	s := open(t, mcpbridge.New(server), nil)
	done := make(chan error, 1)
	go func() {
		_, err := s.HandleMCP(t.Context(), json.RawMessage(call(1, "wait", `{}`)))
		done <- err
	}()
	<-p.started
	if out := rpc(t, s, initialize); !strings.Contains(out, `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("second initialize = %s", out)
	}
	if err := <-done; !errors.Is(err, mcpbridge.ErrClosed) {
		t.Errorf("request of the old connection = %v, want ErrClosed", err)
	}
	rpc(t, s, initialized)
	if out := rpc(t, s, call(2, "add", `{"a":1,"b":2}`)); !strings.Contains(out, `"sum":3`) {
		t.Errorf("after reinitialize = %s", out)
	}
	if n := countSessions(server); n != 1 {
		t.Errorf("server has %d sessions, want 1", n)
	}
}

func TestNewMCPSession(t *testing.T) {
	t.Parallel()
	server, _ := newServer(t)
	b := mcpbridge.New(server)
	h, err := b.NewMCPSession(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := h.(*mcpbridge.Session)
	if !ok {
		t.Fatalf("NewMCPSession returned a %T", h)
	}
	var _ io.Closer = s
	rpc(t, h, initialize)
	if n := countSessions(server); n != 1 {
		t.Errorf("server has %d sessions, want 1", n)
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	if n := countSessions(server); n != 0 {
		t.Errorf("server has %d sessions after Close, want 0", n)
	}
}

func TestNewPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("New(nil) did not panic")
		}
	}()
	mcpbridge.New(nil)
}

func FuzzHandleMCP(f *testing.F) {
	for _, seed := range []string{
		initialize, initialized,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		call(2, "add", `{"a":1,"b":2}`),
		`{"jsonrpc":"2.0","id":3,"result":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`, //nolint:misspell // the MCP method's name
		`{"jsonrpc":"2.0","id":"s","method":"ping","params":null}`,
		`[1,2]`, `null`, `{`,
	} {
		f.Add([]byte(seed))
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "fuzz", Version: "v1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "add"}, func(_ context.Context, _ *mcp.CallToolRequest, in addIn) (*mcp.CallToolResult, addOut, error) {
		return nil, addOut{Sum: in.A + in.B}, nil
	})
	b := mcpbridge.New(server)
	f.Fuzz(func(t *testing.T, msg []byte) {
		s, err := b.NewSession(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		rpc(t, s, initialize)
		rpc(t, s, initialized)
		out, err := s.HandleMCP(t.Context(), msg)
		if err != nil {
			t.Fatalf("HandleMCP(%q) = %v", msg, err)
		}
		if out != nil && !json.Valid(out) {
			t.Fatalf("HandleMCP(%q) = %q, not JSON", msg, out)
		}
	})
}

func countSessions(s *mcp.Server) int {
	n := 0
	for range s.Sessions() {
		n++
	}
	return n
}

// syncBuffer is a bytes.Buffer safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
