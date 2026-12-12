package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrClosed is returned by HandleMCP, NewSession and NewMCPSession after
// Close, and by HandleMCP for a request whose session closed before the
// server answered it.
var ErrClosed = errors.New("mcpbridge: closed")

// Handler is the method set of an in-process MCP handler, as an alias of
// an unnamed interface type. claude/headless declares its
// MCPSessionHandler the same way, so [Bridge.NewMCPSession] implements
// headless.MCPSessionFactory without either package importing the other.
type Handler = interface {
	HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error)
}

// SendFunc delivers a JSON-RPC message from the server to the client, such
// as a notification, and returns once the client has taken it. It is an
// alias of an unnamed function type, like headless.MCPSendFunc.
type SendFunc = func(ctx context.Context, message json.RawMessage) error

// Option configures a [Bridge].
type Option func(*Bridge)

// WithLogger logs at debug level what the bridge drops or refuses:
// server-to-client requests, notifications without a [SendFunc] or that
// the SendFunc failed to deliver, responses from the client, and
// responses to requests the client canceled. A nil logger, the default,
// logs nothing.
func WithLogger(l *slog.Logger) Option {
	return func(b *Bridge) { b.log = l }
}

// Bridge serves an MCP server from the official Go SDK
// (github.com/modelcontextprotocol/go-sdk/mcp) one JSON-RPC message at a
// time, in this process: each call of HandleMCP takes one message from the
// client and returns the server's response.
//
// Each [Session] is one MCP connection to the server, with its own
// initialize handshake and state. [Bridge.NewSession] and
// [Bridge.NewMCPSession] create one per client; [Bridge.HandleMCP] serves
// a single default session, created on its first message, for hosts with
// one client.
//
// A Bridge is safe for concurrent use. The zero Bridge has no server and
// is not usable: create one with [New].
type Bridge struct {
	server *mcp.Server
	log    *slog.Logger

	mu     sync.Mutex
	def    *Session // the session of HandleMCP
	closed bool
}

// New returns a Bridge serving server. It panics if server is nil.
// Options: [WithLogger] (default: no logging).
//
// Do not set the server's KeepAlive option: the bridge answers the
// server's pings with an error, so keepalive would close every session.
func New(server *mcp.Server, opts ...Option) *Bridge {
	if server == nil {
		panic("mcpbridge: New with a nil server")
	}
	b := &Bridge{server: server}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	if b.log == nil {
		b.log = slog.New(slog.DiscardHandler)
	}
	return b
}

// NewSession connects a new session to the server. The session's message
// handlers run with ctx's values, but not its cancellation or deadline: a
// request is canceled when its HandleMCP context ends or the session
// closes. send delivers the server's notifications to the client; when it
// is nil, they are dropped. The caller closes the session.
//
// It returns [ErrClosed] after [Bridge.Close], or the SDK's error when the
// server cannot connect.
func (b *Bridge) NewSession(ctx context.Context, send SendFunc) (*Session, error) {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	return newSession(ctx, b, send)
}

// NewMCPSession is NewSession with the result as a [Handler]; the dynamic
// type is *Session, which is an [io.Closer]. It implements
// headless.MCPSessionFactory, so that
//
//	headless.WithSDKMCPServer("app", mcpbridge.New(server))
//
// gives each claude session a session of its own, closed when the claude
// session ends, with send carrying notifications to the CLI.
func (b *Bridge) NewMCPSession(ctx context.Context, send SendFunc) (Handler, error) {
	s, err := b.NewSession(ctx, send)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// HandleMCP serves message on the bridge's default session, which it
// connects on the first call, with that call's ctx as NewSession's, and
// without a [SendFunc]: the server's notifications are dropped. See [Session.HandleMCP] for the message
// handling and errors. Use it only when one client talks to the bridge;
// give each client its own session with [Bridge.NewSession].
func (b *Bridge) HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error) {
	s, err := b.defaultSession(ctx)
	if err != nil {
		return nil, err
	}
	return s.HandleMCP(ctx, message)
}

// defaultSession returns the session of HandleMCP, connecting it first
// with ctx's values.
func (b *Bridge) defaultSession(ctx context.Context) (*Session, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, ErrClosed
	}
	if b.def == nil {
		s, err := newSession(ctx, b, nil)
		if err != nil {
			return nil, err
		}
		b.def = s
	}
	return b.def, nil
}

// Close closes the default session of HandleMCP, if it was connected, and
// makes HandleMCP, NewSession and NewMCPSession return [ErrClosed]. It
// leaves sessions from NewSession and NewMCPSession to their owners and
// does not touch the server. It waits as [Session.Close] does and returns
// its error. Later calls return nil.
func (b *Bridge) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	def := b.def
	b.mu.Unlock()
	if def == nil {
		return nil
	}
	return def.Close()
}
