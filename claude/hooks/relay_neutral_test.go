package hooks_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

// mcpServerFactory is a minimal MCP server: it answers initialize and
// tools/list the way any spec-following server does and ignores
// notifications.
type mcpServerFactory struct{}

func (mcpServerFactory) NewMCPSession(context.Context, hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	return mcpServerFactory{}, nil
}

func (mcpServerFactory) HandleMCP(_ context.Context, m json.RawMessage) (json.RawMessage, error) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal(m, &req); err != nil {
		return nil, err
	}
	if len(req.ID) == 0 {
		return nil, nil // notification
	}
	var result string
	switch req.Method {
	case "initialize":
		result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"test","version":"1"}}`
	case "tools/list":
		result = `{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}`
	default:
		return json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"method not found"}}`, req.ID)), nil
	}
	return json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)), nil
}

// TestRelayMCPAnyStdioClient drives RelayMCP the way any stdio MCP client
// (Codex, an editor, a plain script) does: raw JSON-RPC lines over the
// pipes, with no Claude-specific environment or settings involved.
func TestRelayMCPAnyStdioClient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		client  string
		lines   []string // requests, one per line
		wantIDs []string
		want    []string // substring of each reply, in order
	}{
		{
			name:    "codex-style handshake",
			client:  "codex",
			lines:   []string{`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"codex","version":"0"}}}`, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
			wantIDs: []string{"0", "1"},
			want:    []string{`"serverInfo"`, `"name":"echo"`},
		},
		{
			name:    "string ids and unknown method",
			client:  "plain-script",
			lines:   []string{`{"jsonrpc":"2.0","id":"a","method":"initialize"}`, `{"jsonrpc":"2.0","id":"b","method":"resources/list"}`},
			wantIDs: []string{`"a"`, `"b"`},
			want:    []string{`"protocolVersion"`, `"code":-32601`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &hooks.Server{}
			s.OnMCP("tools", mcpServerFactory{})
			env := session(t, s, tc.client)

			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			errc := make(chan error, 1)
			go func() {
				err := hooks.RelayMCP(t.Context(), env, "tools", inR, outW)
				_ = outW.Close()
				errc <- err
			}()

			replies := bufio.NewScanner(outR)
			n := 0
			for _, l := range tc.lines {
				if _, err := io.WriteString(inW, l+"\n"); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(l, `"id"`) {
					continue // notifications get no reply
				}
				if !replies.Scan() {
					t.Fatalf("no reply to %s: %v", l, replies.Err())
				}
				var got struct {
					JSONRPC string          `json:"jsonrpc"`
					ID      json.RawMessage `json:"id"`
				}
				if err := json.Unmarshal(replies.Bytes(), &got); err != nil {
					t.Fatalf("reply %q is not JSON: %v", replies.Text(), err)
				}
				if got.JSONRPC != "2.0" || string(got.ID) != tc.wantIDs[n] {
					t.Errorf("reply %d = %s, want id %s", n, replies.Text(), tc.wantIDs[n])
				}
				if !strings.Contains(replies.Text(), tc.want[n]) {
					t.Errorf("reply %d = %s, want it to contain %s", n, replies.Text(), tc.want[n])
				}
				n++
			}
			_ = inW.Close()
			if n != len(tc.want) {
				t.Errorf("got %d replies, want %d", n, len(tc.want))
			}
			if err := <-errc; err != nil {
				t.Fatalf("RelayMCP: %v", err)
			}
		})
	}
}
