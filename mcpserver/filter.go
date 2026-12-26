package mcpserver

import (
	"context"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolFilter decides whether the caller behind ctx may see and call t. It
// runs for every tool on tools/list and for the called tool on tools/call,
// with the context of that request, so a filter can differ per principal:
// put the principal in the request context with HTTP middleware in front
// of [Server.Handler] and read it here.
//
// A filter narrows what the model is offered; it is not authorization (the
// API still checks every call) and it must not panic. It must be safe for
// concurrent use and fast. The Tool is shared: do not modify it. A panic is
// recovered and logged, and hides the tool.
type ToolFilter func(ctx context.Context, t Tool) bool

// AllowClasses returns a filter that accepts the tools of the given
// classes. It is the building block of presets: AllowClasses(ClassRead)
// offers the read tools only.
func AllowClasses(classes ...Class) ToolFilter {
	classes = slices.Clone(classes)
	return func(_ context.Context, t Tool) bool { return slices.Contains(classes, t.Class) }
}

// AllowNames returns a filter that accepts the tools with the given names.
func AllowNames(names ...string) ToolFilter {
	names = slices.Clone(names)
	return func(_ context.Context, t Tool) bool { return slices.Contains(names, t.Name) }
}

// AnyOf returns a filter that accepts a tool when any of fs does, for
// example a preset's classes plus tools named one by one. With no filters
// it accepts nothing.
func AnyOf(fs ...ToolFilter) ToolFilter {
	fs = slices.Clone(fs)
	return func(ctx context.Context, t Tool) bool {
		for _, f := range fs {
			if f(ctx, t) {
				return true
			}
		}
		return false
	}
}

// ToolsFor returns the tools that [WithToolFilter] and
// [WithPermissionFilter] offer to the caller behind ctx, sorted by name, as
// [Server.Tools] does (all the tools, without a filter).
func (s *Server) ToolsFor(ctx context.Context) []Tool {
	all := s.Tools()
	if !s.c.filtered() {
		return all
	}
	return slices.DeleteFunc(all, func(t Tool) bool { return !s.allow(ctx, t) })
}

// filtered reports whether any filter limits the tools.
func (c *config) filtered() bool { return c.filter != nil || c.can != nil }

// allow applies the filters to t, and hides t when one of them panics (the
// panic is logged), so a faulty filter fails closed instead of taking the
// process down.
func (s *Server) allow(ctx context.Context, t Tool) (ok bool) {
	defer func() {
		if p := recover(); p != nil {
			if s.c.logger != nil {
				s.c.logger.ErrorContext(ctx, "mcpserver: tool filter panicked; the tool is hidden", "tool", t.Name, "panic", fmt.Sprint(p))
			}
			ok = false
		}
	}()
	return (s.c.filter == nil || s.c.filter(ctx, t)) && (s.c.can == nil || s.c.can(ctx, t.Permission))
}

// visible reports whether the filters let the caller see the tool name.
func (s *Server) visible(ctx context.Context, name string) bool {
	b, ok := s.byName[name]
	return ok && s.allow(ctx, b.Tool)
}

// filterMiddleware applies the filters to tools/list and tools/call.
func (s *Server) filterMiddleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch method {
			case "tools/call":
				if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil && !s.visible(ctx, call.Params.Name) {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("unknown tool %q", call.Params.Name)}
				}
			case "tools/list":
				res, err := next(ctx, method, req)
				if list, ok := res.(*mcp.ListToolsResult); err == nil && ok {
					list.Tools = slices.DeleteFunc(list.Tools, func(t *mcp.Tool) bool { return !s.visible(ctx, t.Name) })
				}
				return res, err
			}
			return next(ctx, method, req)
		}
	}
}
