package headless_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

// mcpFactory is an MCPSessionFactory that records what happens to it.
type mcpFactory struct {
	failures int  // NewMCPSession calls that fail before one succeeds
	nilOK    bool // return a nil handler and no error

	mu       sync.Mutex
	calls    int
	sessions []*mcpSession
	sends    []headless.MCPSendFunc
}

func (*mcpFactory) HandleMCP(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("shared handler called")
}

func (f *mcpFactory) NewMCPSession(_ context.Context, send headless.MCPSendFunc) (headless.MCPSessionHandler, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failures {
		return nil, errors.New("factory down")
	}
	if f.nilOK {
		return nil, nil //nolint:nilnil // a factory that breaks its contract
	}
	s := &mcpSession{n: len(f.sessions) + 1, send: send}
	f.sessions = append(f.sessions, s)
	f.sends = append(f.sends, send)
	return s, nil
}

// mcpSession answers every request with its number; the method "notify"
// first sends a notification to the CLI.
type mcpSession struct {
	n    int
	send headless.MCPSendFunc

	mu      sync.Mutex
	methods []string
	closed  int
}

func (s *mcpSession) HandleMCP(ctx context.Context, msg json.RawMessage) (json.RawMessage, error) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.methods = append(s.methods, req.Method)
	s.mu.Unlock()
	if req.Method == "notify" {
		if err := s.send(ctx, json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info","data":"hi"}}`)); err != nil {
			return nil, err
		}
	}
	return fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"result":{"session":%d}}`, req.ID, s.n), nil
}

func (s *mcpSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed++
	return nil
}

// mcpRequest is an mcp_message request for the server "app".
func mcpRequest(id int, method string) string {
	return fmt.Sprintf(`{"subtype":"mcp_message","server_name":"app","message":{"jsonrpc":"2.0","id":%d,"method":%q}}`, id, method)
}

func TestMCPSessionFactory(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		factory  *mcpFactory
		want     [][]string // parts of answer lines
		sessions int
	}{
		{
			name:     "one handler for the session",
			factory:  &mcpFactory{},
			want:     [][]string{{`"request_id":"fake_1"`, `"result":{"session":1}`}, {`"request_id":"fake_2"`, `"result":{"session":1}`}},
			sessions: 1,
		},
		{
			name:    "failure is answered and retried",
			factory: &mcpFactory{failures: 1},
			want: [][]string{
				{`"request_id":"fake_1"`, `"code":-32603`, `"id":1`, `MCP session for server \"app\": factory down`},
				{`"request_id":"fake_2"`, `"result":{"session":1}`},
			},
			sessions: 1,
		},
		{
			name:    "nil handler",
			factory: &mcpFactory{nilOK: true},
			want: [][]string{
				{`"request_id":"fake_1"`, `"code":-32603`, `no handler`},
				{`"request_id":"fake_2"`, `"code":-32603`, `no handler`},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, c := fake(t, callback(mcpRequest(1, "initialize"), mcpRequest(2, "tools/list")))
			if _, err := c.Run(t.Context(), "hi", headless.WithSDKMCPServer("app", tt.factory)); err != nil {
				t.Fatal(err)
			}
			call := calls(t, f)[0]
			for _, parts := range tt.want {
				if !stdinHas(call, parts...) {
					t.Errorf("no input line with %q in %q", parts, call.Stdin)
				}
			}
			if len(tt.factory.sessions) != tt.sessions {
				t.Fatalf("sessions = %d, want %d", len(tt.factory.sessions), tt.sessions)
			}
			for _, s := range tt.factory.sessions {
				if s.closed != 1 {
					t.Errorf("session %d closed %d times", s.n, s.closed)
				}
			}
		})
	}
}

func TestMCPSessionPerSession(t *testing.T) {
	t.Parallel()
	// Three requests in flight at once race to create the handler; the
	// "notify" request sends a notification that the fake acknowledges.
	s := headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Request(mcpRequest(1, "initialize")), headlesstest.Expect("control_response"),
		headlesstest.Request(mcpRequest(2, "a")),
		headlesstest.Request(mcpRequest(3, "b")),
		headlesstest.Request(mcpRequest(4, "c")),
		headlesstest.Expect("control_response"), headlesstest.Expect("control_response"), headlesstest.Expect("control_response"),
		headlesstest.Request(mcpRequest(5, "notify")),
		headlesstest.Expect("control_request:mcp_message"), headlesstest.Respond(`{}`),
		headlesstest.Expect("control_response"),
		headlesstest.Emit(headlesstest.Result("done")),
		headlesstest.WaitEOF(),
	}
	f, c := fake(t, s)
	factory := &mcpFactory{}
	plain := headless.MCPHandlerFunc(func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"jsonrpc":"2.0","id":9,"result":{"plain":true}}`), nil
	})
	for range 2 {
		if _, err := c.Run(t.Context(), "hi", headless.WithSDKMCPServer("app", factory), headless.WithSDKMCPServer("plain", plain)); err != nil {
			t.Fatal(err)
		}
	}
	if len(factory.sessions) != 2 || factory.calls != 2 {
		t.Fatalf("sessions = %d, factory calls = %d, want 2 and 2", len(factory.sessions), factory.calls)
	}
	for i, s := range factory.sessions {
		got := slices.Clone(s.methods)
		slices.Sort(got[1:4])
		if want := []string{"initialize", "a", "b", "c", "notify"}; !slices.Equal(got, want) {
			t.Errorf("session %d methods = %q, want %q", s.n, got, want)
		}
		if s.closed != 1 {
			t.Errorf("session %d closed %d times", s.n, s.closed)
		}
		call := calls(t, f)[i]
		if !stdinHas(call, `"type":"control_request"`, `"subtype":"mcp_message"`, `"server_name":"app"`, `"method":"notifications/message"`) {
			t.Errorf("run %d: no notification in %q", i, call.Stdin)
		}
		if !stdinHas(call, `"request_id":"fake_5"`, fmt.Sprintf(`"result":{"session":%d}`, s.n)) {
			t.Errorf("run %d: no answer to notify in %q", i, call.Stdin)
		}
	}
	err := factory.sends[0](t.Context(), json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/message"}`))
	if !errors.Is(err, headless.ErrClosed) {
		t.Errorf("send after the session = %v, want ErrClosed", err)
	}
}
