package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
)

// MCPHandler serves an in-process ("sdk") MCP server: it receives each
// JSON-RPC message the CLI sends to the server and returns the JSON-RPC
// response, or nil for notifications. It is called in its own goroutine
// per message; ctx is canceled when the CLI withdraws the request or the
// session ends. A returned error is answered with a JSON-RPC error.
type MCPHandler interface {
	HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error)
}

// MCPHandlerFunc adapts a function to [MCPHandler].
type MCPHandlerFunc func(ctx context.Context, message json.RawMessage) (json.RawMessage, error)

// HandleMCP calls f.
func (f MCPHandlerFunc) HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error) {
	return f(ctx, message)
}

// WithSDKMCPServer serves the MCP server name in this process with h: it
// is declared to the CLI as {"type":"sdk","name":name} in --mcp-config,
// and its JSON-RPC traffic travels over the control protocol. Its tools
// appear to Claude as "mcp__<name>__<tool>". Repeated calls add servers.
func WithSDKMCPServer(name string, h MCPHandler) Option {
	return func(c *config) {
		if name == "" || h == nil {
			c.invalid("SDK MCP server needs a name and a handler")
			return
		}
		if c.sdkServers == nil {
			c.sdkServers = map[string]MCPHandler{}
		}
		c.sdkServers[name] = h
	}
}

// sdkServerConfigs returns the --mcp-config entries of SDK servers.
func (c *config) sdkServerConfigs() map[string]any {
	out := map[string]any{}
	for name := range maps.Keys(c.sdkServers) {
		out[name] = map[string]string{"type": "sdk", "name": name}
	}
	return out
}

// answerMCP handles an mcp_message request.
func (s *Session) answerMCP(ctx context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		ServerName string          `json:"server_name"`
		Message    json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("headless: mcp_message request: %w", err)
	}
	var head struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(req.Message, &head)
	rpcError := func(code int, msg string) json.RawMessage {
		id := head.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		data, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": id,
			"error": map[string]any{"code": code, "message": msg},
		})
		return data
	}
	var resp json.RawMessage
	if h, ok := s.cfg.sdkServers[req.ServerName]; !ok {
		resp = rpcError(-32601, "Server '"+req.ServerName+"' not found")
	} else if out, err := h.HandleMCP(ctx, req.Message); err != nil {
		resp = rpcError(-32603, err.Error())
	} else {
		resp = out
	}
	if len(resp) == 0 {
		resp = json.RawMessage(`{"jsonrpc":"2.0","result":{}}`)
	}
	return map[string]any{"mcp_response": resp}, nil
}
