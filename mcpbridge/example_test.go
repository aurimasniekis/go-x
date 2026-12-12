package mcpbridge_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpbridge"
)

type weatherIn struct {
	City string `json:"city" jsonschema:"the city to report on"`
}

type weatherOut struct {
	Forecast string `json:"forecast"`
}

// newWeatherServer returns an MCP server with one typed tool, whose input
// schema the SDK infers from weatherIn.
func newWeatherServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "weather", Version: "v1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "forecast", Description: "Tomorrow's weather in a city"},
		func(_ context.Context, _ *mcp.CallToolRequest, in weatherIn) (*mcp.CallToolResult, weatherOut, error) {
			return nil, weatherOut{Forecast: "sunny in " + in.City}, nil
		})
	return server
}

// Example serves a typed tool through the bridge with raw JSON-RPC
// messages, as an in-process MCP host such as claude/headless sends them.
// With claude/headless, the whole wiring is
// headless.WithSDKMCPServer("weather", mcpbridge.New(server)).
func Example() {
	bridge := mcpbridge.New(newWeatherServer())
	defer func() { _ = bridge.Close() }()

	ctx := context.Background()
	for _, msg := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"host","version":"v1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"forecast","arguments":{"city":"Vilnius"}}}`,
	} {
		resp, err := bridge.HandleMCP(ctx, json.RawMessage(msg))
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		if resp == nil {
			continue // a notification
		}
		var r struct {
			Result struct {
				ServerInfo        *mcp.Implementation `json:"serverInfo"`
				StructuredContent *weatherOut         `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(resp, &r); err != nil {
			fmt.Println("error:", err)
			return
		}
		if r.Result.ServerInfo != nil {
			fmt.Println("initialized:", r.Result.ServerInfo.Name)
		}
		if r.Result.StructuredContent != nil {
			fmt.Println("forecast:", r.Result.StructuredContent.Forecast)
		}
	}
	// Output:
	// initialized: weather
	// forecast: sunny in Vilnius
}

// NewMCPSession gives each client a session of its own, with a function
// that carries the server's notifications to the client. claude/headless
// calls it once per claude session.
func ExampleBridge_NewMCPSession() {
	server := newWeatherServer()
	bridge := mcpbridge.New(server)

	ctx := context.Background()
	send := func(_ context.Context, msg json.RawMessage) error {
		fmt.Println("to the client:", string(msg))
		return nil
	}
	session, err := bridge.NewMCPSession(ctx, send)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	if closer, ok := session.(io.Closer); ok { // a *mcpbridge.Session
		defer func() { _ = closer.Close() }()
	}

	for _, msg := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"host","version":"v1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	} {
		if _, err := session.HandleMCP(ctx, json.RawMessage(msg)); err != nil {
			fmt.Println("error:", err)
			return
		}
	}
	// A notification from the server reaches the client through send.
	for ss := range server.Sessions() {
		_ = ss.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: "warmup", Message: "cache warmed", Progress: 1, Total: 1})
	}
	// Output:
	// to the client: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"warmup","message":"cache warmed","progress":1,"total":1}}
}
