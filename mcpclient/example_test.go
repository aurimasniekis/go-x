package mcpclient_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpclient"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// Example opens a pool over in-memory transports (a real deployment returns
// [mcpclient.HTTPTransport] from the dial function), lists a server's tools
// under their namespaced names and calls one.
func Example() {
	dial := func(ctx context.Context, srv mcpclient.Server) (mcp.Transport, error) {
		s := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, nil)
		mcp.AddTool(s, &mcp.Tool{Name: "greet", Description: "Greet someone."},
			func(_ context.Context, _ *mcp.CallToolRequest, in struct {
				Name string `json:"name"`
			},
			) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello " + in.Name}}}, nil, nil
			})
		client, server := mcp.NewInMemoryTransports()
		if _, err := s.Connect(ctx, server, nil); err != nil {
			return nil, err
		}
		return client, nil
	}
	pool, err := mcpclient.NewPool(dial)
	if err != nil {
		panic(err)
	}
	defer pool.Close()

	ctx := context.Background()
	srv := mcpclient.Server{ID: "srv_1", Slug: "greeter"}
	tools, err := pool.Tools(ctx, "run_1", srv)
	if err != nil {
		panic(err)
	}
	for _, t := range tools {
		fmt.Println(t.QualifiedName(), "-", t.Description)
	}
	res, err := pool.Call(ctx, "run_1", srv, "greet", []byte(`{"name":"Ada"}`))
	if err != nil {
		panic(err)
	}
	fmt.Println(res.Text())
	// Output:
	// greeter__greet - Greet someone.
	// hello Ada
}

// ExampleSplitName routes a namespaced tool name back to its server and
// tool.
func ExampleSplitName() {
	name := mcpclient.Namespace("files", "read_file")
	slug, tool, ok := mcpclient.SplitName(name)
	fmt.Println(name, slug, tool, ok)
	// Output: files__read_file files read_file true
}

// ExampleHTTPTransport builds the transport for an operator-configured MCP
// endpoint: a trusted-endpoint policy admits that one local address over
// plain http, and the header is sent with every request.
func ExampleHTTPTransport() {
	policy, _, err := netpolicy.TrustedEndpoint("http://localhost:8080")
	if err != nil {
		panic(err)
	}
	tr, err := mcpclient.HTTPTransport("http://localhost:8080/mcp",
		map[string]string{"Authorization": "Bearer token"}, &policy, mcpclient.WithMaxBody(4<<20))
	fmt.Println(tr != nil, err)
	// Output: true <nil>
}

// ExamplePool_Call shows the errors to branch on: the text is safe to give
// to an agent.
func ExamplePool_Call() {
	pool, err := mcpclient.NewPool(func(context.Context, mcpclient.Server) (mcp.Transport, error) {
		return nil, fmt.Errorf("dial 10.0.0.5:443: %w", netpolicy.ErrBlockedAddress)
	})
	if err != nil {
		panic(err)
	}
	defer pool.Close()
	_, err = pool.Call(context.Background(), "run_1", mcpclient.Server{ID: "srv_1", Slug: "intranet"}, "x", nil)
	fmt.Println(err)
	fmt.Println(errors.Is(err, mcpclient.ErrDenied))
	// Output:
	// mcpclient: intranet: the egress policy does not allow its address
	// true
}

// ExamplePool_Serve re-serves one tool of an upstream server as an
// in-process [mcp.Server]: the agent side sees only the allowed tool, calls
// go through the pool, and the upstream's credentials stay with the pool.
func ExamplePool_Serve() {
	type in struct {
		Name string `json:"name"`
	}
	dial := func(ctx context.Context, _ mcpclient.Server) (mcp.Transport, error) {
		s := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, nil)
		mcp.AddTool(s, &mcp.Tool{Name: "greet", Description: "Greet someone."},
			func(_ context.Context, _ *mcp.CallToolRequest, a in) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello " + a.Name}}}, nil, nil
			})
		mcp.AddTool(s, &mcp.Tool{Name: "delete_all"},
			func(context.Context, *mcp.CallToolRequest, in) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "deleted"}}}, nil, nil
			})
		client, server := mcp.NewInMemoryTransports()
		if _, err := s.Connect(ctx, server, nil); err != nil {
			return nil, err
		}
		return client, nil
	}
	pool, err := mcpclient.NewPool(dial)
	if err != nil {
		panic(err)
	}
	defer pool.Close()

	ctx := context.Background()
	upstream := mcpclient.Server{ID: "srv_1", Slug: "greeter"}
	served, err := pool.Serve(ctx, "run_1", upstream, []string{"greet"})
	if err != nil {
		panic(err)
	}

	// The agent side: connect to the served server like to any other.
	ct, st := mcp.NewInMemoryTransports()
	if _, err := served.Connect(ctx, st, nil); err != nil {
		panic(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		panic(err)
	}
	defer func() { _ = cs.Close() }()
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			panic(err)
		}
		fmt.Println("tool:", t.Name)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "greet", Arguments: map[string]any{"name": "Ada"}})
	if err != nil {
		panic(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	// Output:
	// tool: greet
	// hello Ada
}
