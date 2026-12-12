// Package mcpbridge serves an MCP server built with the official Go SDK
// (github.com/modelcontextprotocol/go-sdk/mcp) in this process, one
// JSON-RPC message at a time. It is the server side of in-process ("sdk")
// MCP servers, where the host passes each message of the client to a Go
// function and returns the answer, as
// github.com/aurimasniekis/go-x/claude/headless does for Claude Code: the
// tools run in the Go program even when claude runs over SSH or in a
// container.
//
//	server := mcp.NewServer(&mcp.Implementation{Name: "app", Version: "v1"}, nil)
//	mcp.AddTool(server, &mcp.Tool{Name: "lookup", Description: "Look up a ticket"}, lookup)
//	res, err := client.Run(ctx, "What is ticket 42 about?",
//		headless.WithSDKMCPServer("app", mcpbridge.New(server)))
//
// # Entry points
//
// [New] wraps a server in a [*Bridge]. Each [*Session] is one MCP
// connection to the server, with its own initialize handshake:
// [Bridge.NewSession] creates one, and [Bridge.NewMCPSession] does the
// same with the signature of claude/headless's MCPSessionFactory, so a
// Bridge gives every claude session a session of its own without this
// package importing headless. [Session.HandleMCP] takes a message from the
// client and returns the server's response. [Bridge.HandleMCP] serves a
// single default session for hosts with one client.
//
// # Traffic from the server
//
// The host's channel carries the client's messages and their responses.
// The server's notifications (logging, progress, list changes, resource
// updates) go to the [SendFunc] given to NewSession, and are dropped
// without one. The server's requests to the client (sampling,
// elicitation, roots, ping) fail at once with a JSON-RPC error, because
// the client's answers have no way back; so do the server's keepalive
// pings, which is why a bridged server must not set KeepAlive.
// [WithLogger] logs what is dropped or refused, at debug level.
//
// # Concurrency and zero values
//
// [Bridge] and [Session] are safe for concurrent use: hosts call HandleMCP
// from one goroutine per message, and the server handles requests
// concurrently as the SDK does. The zero Bridge and the zero Session are
// not usable; create them with New and NewSession.
package mcpbridge
