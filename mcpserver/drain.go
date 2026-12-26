package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/httpserver"
)

// endListenOnDrain ends a subscriptions/listen request when the
// [httpserver.Group] serving it starts to shut down: the SDK keeps such a
// request open until its context ends, so it would hold up the drain for the
// whole shutdown timeout. Its context is canceled, and the SDK then answers
// it as a completed subscription. Every other method, tools/call above all,
// keeps its context, and so does a request no group serves.
func endListenOnDrain(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		drain := httpserver.Draining(ctx)
		if method != "subscriptions/listen" || drain == nil {
			return next(ctx, method, req)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-drain:
				cancel()
			case <-ctx.Done():
			}
		}()
		return next(ctx, method, req)
	}
}
