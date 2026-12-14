package mcpclient_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/mcpclient"
)

const testIdle = 10 * time.Minute

// env is an in-process upstream: Dial connects a fresh test server over
// in-memory transports and counts what happens.
type env struct {
	t   *testing.T
	clk *clock.Fake

	dials   atomic.Int32
	dialErr atomic.Pointer[error]

	// gate, when set before the first dial, makes Dial wait until it is
	// closed; dialing signals on dialing first.
	gate    chan struct{}
	dialing chan struct{}

	// hold tool: signals on entered, then waits for release or its context.
	entered chan struct{}
	release chan struct{}

	// closed receives once per upstream session that ended.
	closed chan struct{}
	last   atomic.Pointer[mcp.ServerSession]

	// dialCtx is the context of the latest Dial call; dupTools makes the
	// upstream repeat one tool name on endless list pages.
	dialCtx  atomic.Pointer[context.Context]
	dupTools bool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return &env{
		t: t, clk: clock.NewFake(time.Unix(1_700_000_000, 0)),
		dialing: make(chan struct{}, 64), entered: make(chan struct{}, 64), release: make(chan struct{}),
		closed: make(chan struct{}, 64),
	}
}

func (e *env) pool(opts ...mcpclient.PoolOption) *mcpclient.Pool {
	e.t.Helper()
	opts = append([]mcpclient.PoolOption{mcpclient.WithClock(e.clk), mcpclient.WithIdleTimeout(testIdle)}, opts...)
	p, err := mcpclient.NewPool(e.dial, opts...)
	if err != nil {
		e.t.Fatalf("NewPool: %v", err)
	}
	e.t.Cleanup(p.Close)
	return p
}

type echoIn struct {
	Text string `json:"text,omitempty"`
}

func (e *env) dial(ctx context.Context, _ mcpclient.Server) (mcp.Transport, error) {
	e.dials.Add(1)
	e.dialCtx.Store(&ctx)
	e.dialing <- struct{}{}
	if e.gate != nil {
		select {
		case <-e.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p := e.dialErr.Load(); p != nil {
		return nil, *p
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, nil)
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	mcp.AddTool(s, &mcp.Tool{Name: "echo", Description: "Echo text.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return text("echo:" + in.Text), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "big"}, func(context.Context, *mcp.CallToolRequest, echoIn) (*mcp.CallToolResult, any, error) {
		return text(strings.Repeat("x", 5000)), nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "bad"}, func(context.Context, *mcp.CallToolRequest, echoIn) (*mcp.CallToolResult, any, error) {
		r := text("it failed")
		r.IsError = true
		return r, nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "hold"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ echoIn) (*mcp.CallToolResult, any, error) {
		e.entered <- struct{}{}
		select {
		case <-e.release:
		case <-ctx.Done():
		}
		return text("held"), nil, nil
	})
	s.AddTool(&mcp.Tool{Name: "reject", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return nil, errors.New("rejected with detail 10.0.0.1")
		})
	if e.dupTools {
		s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/list" {
					return &mcp.ListToolsResult{
						Tools:      []*mcp.Tool{{Name: "dup", InputSchema: map[string]any{"type": "object"}}},
						NextCursor: "more",
					}, nil
				}
				return next(ctx, method, req)
			}
		})
	}
	ct, st := mcp.NewInMemoryTransports()
	ss, err := s.Connect(ctx, st, nil)
	if err != nil {
		return nil, err
	}
	e.last.Store(ss)
	go func() {
		_ = ss.Wait()
		e.closed <- struct{}{}
	}()
	return ct, nil
}

// awaitClosed blocks until n upstream sessions have ended.
func (e *env) awaitClosed(n int) {
	e.t.Helper()
	for range n {
		<-e.closed
	}
}

// awaitTimers blocks until the fake clock has n pending timers.
func (e *env) awaitTimers(n int) {
	e.t.Helper()
	if err := e.clk.AwaitWaiters(e.t.Context(), n); err != nil {
		e.t.Fatalf("AwaitWaiters: %v", err)
	}
}

func srv(id string) mcpclient.Server { return mcpclient.Server{ID: id, Slug: id} }
