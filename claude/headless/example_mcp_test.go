package headless_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

// counterServer is an MCP server that keeps state per claude session: each
// session gets its own counterSession.
type counterServer struct{ sessions int }

// HandleMCP serves no message: every session gets its own handler.
func (*counterServer) HandleMCP(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("unreachable")
}

// NewMCPSession implements headless.MCPSessionFactory.
func (c *counterServer) NewMCPSession(_ context.Context, _ headless.MCPSendFunc) (headless.MCPSessionHandler, error) {
	c.sessions++
	return &counterSession{n: c.sessions}, nil
}

type counterSession struct{ n int }

func (s *counterSession) HandleMCP(_ context.Context, msg json.RawMessage) (json.RawMessage, error) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return nil, err
	}
	fmt.Printf("session %d: %s\n", s.n, req.Method)
	return json.RawMessage(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{}}`), nil
}

// Close is called when the claude session ends.
func (s *counterSession) Close() error {
	fmt.Printf("session %d: closed\n", s.n)
	return nil
}

// A handler that implements MCPSessionFactory gets a fresh handler per
// claude session, created on the session's first MCP message and closed
// when the session ends. mcpbridge.New returns one for a go-sdk server.
func ExampleMCPSessionFactory() {
	message := func(id int, method string) string {
		return fmt.Sprintf(`{"subtype":"mcp_message","server_name":"counter","message":{"jsonrpc":"2.0","id":%d,"method":%q}}`, id, method)
	}
	client, done := fakeClaude(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Request(message(1, "initialize")), headlesstest.Expect("control_response"),
		headlesstest.Request(message(2, "tools/list")), headlesstest.Expect("control_response"),
		headlesstest.Emit(headlesstest.Result("done")),
		headlesstest.WaitEOF(),
	})
	defer done()

	server := &counterServer{}
	for range 2 {
		if _, err := client.Run(context.Background(), "count", headless.WithSDKMCPServer("counter", server)); err != nil {
			fmt.Println("error:", err)
		}
	}
	// Output:
	// session 1: initialize
	// session 1: tools/list
	// session 1: closed
	// session 2: initialize
	// session 2: tools/list
	// session 2: closed
}
