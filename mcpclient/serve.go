package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Serve returns an in-process [mcp.Server] that offers only the tools named
// in allow of the upstream server srv, for owner. It is how a sandboxed
// agent reaches a remote server without holding its credentials and with
// only some of its tools: connect the returned server to the agent's
// session (for example over an in-memory transport or an MCP bridge), keep
// srv.Headers on the pool's side, and list only the safe tools. A tool not
// in allow does not exist for the agent, so a read-only list stays
// read-only even when the upstream credentials could write.
//
// Serve opens the upstream session if needed, reads its tool list and
// copies the name, title, description, input schema and read-only hint of
// each allowed tool, under its own name (not the namespaced one). The list
// is fixed at construction; build a new server to pick up upstream changes.
// Each call to a served tool is forwarded through [Pool.Call], so slots,
// the call timeout, the idle close with transparent reconnect, the argument
// and result limits and error sanitizing all apply. A failure of the
// forwarded call is returned to the agent as a tool result with IsError set
// whose text is the sanitized [*Error] text; no address, URL or header value
// is in it. Upstream results are passed on as the upstream sent them.
//
// Names in allow are matched exactly; duplicates are ignored. Serve fails
// with [ErrInvalidOption] when allow is empty or holds an empty name, with
// [ErrUnknownTool] when the upstream does not offer an allowed tool (the
// text names the missing tools), and with the errors of [Pool.Tools]
// otherwise. A tool whose input schema is not a JSON object schema is
// reported as [ErrUnknownTool] too, because it cannot be served.
//
// The returned server is safe for concurrent use like any [mcp.Server]. It
// holds no session of its own: closing the pool, or an owner's sessions,
// makes later calls fail with the pool's errors.
func (p *Pool) Serve(ctx context.Context, owner string, srv Server, allow []string) (*mcp.Server, error) {
	if len(allow) == 0 {
		return nil, fmt.Errorf("%w: Serve needs at least one allowed tool", ErrInvalidOption)
	}
	want := make(map[string]bool, len(allow))
	for _, n := range allow {
		if n == "" {
			return nil, fmt.Errorf("%w: Serve got an empty tool name", ErrInvalidOption)
		}
		want[n] = true
	}
	tools, err := p.Tools(ctx, owner, srv)
	if err != nil {
		return nil, err
	}
	slug := srv.slug()
	var picked []Tool
	for _, t := range tools {
		if want[t.Name] {
			picked = append(picked, t)
			delete(want, t.Name)
		}
	}
	if len(want) > 0 {
		missing := make([]string, 0, len(want))
		for _, n := range allow { // keep the caller's order
			if want[n] {
				missing = append(missing, n)
				delete(want, n)
			}
		}
		return nil, newError(ErrUnknownTool, slug, "it does not offer the allowed tools %.200q", missing)
	}

	s := mcp.NewServer(&mcp.Implementation{Name: slug, Version: p.cfg.clientVersion}, nil)
	for _, t := range picked {
		var schema map[string]any
		if err := json.Unmarshal(t.InputSchema, &schema); err != nil || schema == nil || schema["type"] != "object" {
			return nil, newError(ErrUnknownTool, slug, "the tool %.64q has no object input schema", t.Name)
		}
		mt := &mcp.Tool{
			Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: schema,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: t.ReadOnly},
		}
		s.AddTool(mt, p.forward(owner, srv, t.Name))
	}
	return s, nil
}

// forward returns the handler of one served tool.
func (p *Pool) forward(owner string, srv Server, name string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args json.RawMessage
		if req.Params != nil {
			args = req.Params.Arguments
		}
		res, err := p.Call(ctx, owner, srv, name, args)
		if err != nil {
			var e *Error
			if errors.As(err, &e) || errors.Is(err, ErrClosed) || errors.Is(err, ErrInvalidServer) {
				return toolError(err.Error()), nil
			}
			return nil, err
		}
		out, ok := decodeResult(res.JSON)
		if !ok {
			return toolError(newError(ErrUnavailable, srv.slug(), "the result cannot be decoded").Error()), nil
		}
		return out, nil
	}
}

func decodeResult(b json.RawMessage) (*mcp.CallToolResult, bool) {
	var out mcp.CallToolResult
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, false
	}
	return &out, true
}

func toolError(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}
