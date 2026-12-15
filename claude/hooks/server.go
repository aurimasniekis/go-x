package hooks

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"syscall"
	"time"
)

// Defaults of the [Server] limits.
const (
	defaultReadTimeout       = 10 * time.Second
	defaultMaxPending        = 64
	defaultHookTimeout       = time.Minute
	defaultPermissionTimeout = 5 * time.Minute
	maxInFlightMCP           = 32
	// hookMargin is how much longer Claude waits for a command than the
	// server does, so the server's own answer (a deny for permissions)
	// arrives before Claude gives up.
	hookMargin = 5 * time.Second
)

// MCPSendFunc sends a JSON-RPC message from an in-process MCP server to
// Claude Code.
type MCPSendFunc = func(ctx context.Context, message json.RawMessage) error

// MCPSessionHandler handles the JSON-RPC messages of one MCP connection.
// It returns the response, or nil for notifications.
type MCPSessionHandler = interface {
	HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error)
}

// MCPSessionFactory creates the handler for one MCP connection. It has the
// shape of claude/headless's factory and is satisfied by an mcpbridge
// bridge, so `mcpbridge.New(server)` plugs in without adapters. send
// delivers server-initiated messages (notifications) to Claude. The ctx
// carries the registered session that opened the connection: read it with
// [SessionFromContext]. When the connection ends the handler is closed if it implements [io.Closer].
type MCPSessionFactory interface {
	NewMCPSession(ctx context.Context, send MCPSendFunc) (MCPSessionHandler, error)
}

type sessionKey struct{}

// SessionFromContext returns the name of the registered session (the
// argument of [Server.Register]) that opened the MCP connection a
// [MCPSessionFactory] or [MCPSessionHandler] is serving. The ctx passed to
// NewMCPSession and to every HandleMCP call carries it, so a host can serve
// per-session tools. ok is false for a ctx that does not come from a
// [Server].
func SessionFromContext(ctx context.Context) (session string, ok bool) {
	session, ok = ctx.Value(sessionKey{}).(string)
	return session, ok
}

// StatusFunc renders the status line for session from a sanitized
// snapshot. The returned text is printed by the status line command. Its
// ctx ends after [Server.HookTimeout].
type StatusFunc func(ctx context.Context, session string, s StatusSnapshot) string

// Server is the supervising side: it accepts connections from the
// commands Claude Code runs (hooks, status line, MCP relay), checks their
// token and dispatches to the registered callbacks.
//
// Register handlers before Serve. The zero Server is ready to use. All
// methods are safe for concurrent use.
type Server struct {
	// Logger receives connection-level problems; nil keeps the server
	// silent.
	Logger *slog.Logger
	// Network and Address are what children dial, for example "unix" and
	// a socket path. When empty they are taken from the listener passed to
	// Serve. Set them before Serve and treat them as read-only afterwards.
	Network, Address string
	// ReadTimeout bounds how long a connection may take to send its
	// request header (and, for hooks and the status line, its payload);
	// zero means 10 seconds. The deadline is cleared once the request is
	// read.
	ReadTimeout time.Duration
	// MaxPending caps connections that have not authenticated yet; further
	// ones are closed at once. Zero means 64. Idle local connections count
	// toward the limit until they authenticate or time out, so when it is
	// full even permission hooks fail closed with a deny.
	MaxPending int
	// HookTimeout bounds every hook function except PermissionRequest; zero
	// means 1 minute. PermissionTimeout bounds PermissionRequest, which may
	// wait for a person; zero means 5 minutes. When a function exceeds its
	// limit its ctx ends, and a permission is denied. [Registration.Settings]
	// emits the same limits (plus a margin) as the hook timeout, so the
	// server answers before Claude Code gives up on the command.
	HookTimeout, PermissionTimeout time.Duration

	mu       sync.Mutex
	sessions map[string]string // session -> token
	hooks    map[HookEvent]HookFunc
	status   StatusFunc
	mcp      map[string]MCPSessionFactory
	conns    map[net.Conn]string // conn -> session ("" until authenticated)
	pending  int                 // connections not yet authenticated
}

func (s *Server) readTimeout() time.Duration {
	if s.ReadTimeout > 0 {
		return s.ReadTimeout
	}
	return defaultReadTimeout
}

func (s *Server) hookTimeout(e HookEvent) time.Duration {
	if e == HookPermissionRequest {
		if s.PermissionTimeout > 0 {
			return s.PermissionTimeout
		}
		return defaultPermissionTimeout
	}
	if s.HookTimeout > 0 {
		return s.HookTimeout
	}
	return defaultHookTimeout
}

// OnHook sets the function that handles event for every session,
// replacing an earlier one; a nil fn removes it. Events without a function
// answer with an empty output, which lets Claude continue.
func (s *Server) OnHook(event HookEvent, fn HookFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		delete(s.hooks, event)
		return
	}
	if s.hooks == nil {
		s.hooks = map[HookEvent]HookFunc{}
	}
	s.hooks[event] = fn
}

// OnStatusLine sets the status line renderer; nil removes it.
func (s *Server) OnStatusLine(fn StatusFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = fn
}

// OnMCP serves the MCP server name through f; a nil f removes it. The
// server is reached through [RelayMCP], which works for any stdio MCP
// client; Claude Code sees its tools as "mcp__<name>__<tool>".
func (s *Server) OnMCP(name string, f MCPSessionFactory) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f == nil {
		delete(s.mcp, name)
		return
	}
	if s.mcp == nil {
		s.mcp = map[string]MCPSessionFactory{}
	}
	s.mcp[name] = f
}

// Register admits session and returns its credentials. It returns an
// error wrapping [ErrSession] for an empty or already registered name.
func (s *Server) Register(session string) (Registration, error) {
	if session == "" {
		return Registration{}, fmt.Errorf("%w: empty name", ErrSession)
	}
	var tok [32]byte
	if _, err := rand.Read(tok[:]); err != nil {
		return Registration{}, fmt.Errorf("hooks: token: %w", err)
	}
	token := hex.EncodeToString(tok[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.sessions[session]; dup {
		return Registration{}, fmt.Errorf("%w: %q already registered", ErrSession, session)
	}
	if s.sessions == nil {
		s.sessions = map[string]string{}
	}
	s.sessions[session] = token
	return Registration{Session: session, Token: token, server: s}, nil
}

// Unregister revokes session's token and closes the session's open
// connections, so running hook calls see their ctx end and MCP relays stop.
// Later connections with the token are refused. Unknown sessions are
// ignored.
func (s *Server) Unregister(session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, session)
	for c, owner := range s.conns {
		if owner == session {
			_ = c.Close()
		}
	}
}

// authenticate returns the session owning token, in constant time per
// session, and binds c to it so Unregister can close it. It also ends c's
// "pending" state.
func (s *Server) authenticate(c net.Conn, token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	found, name := 0, ""
	for session, t := range s.sessions {
		if subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1 {
			found, name = 1, session
		}
	}
	if found == 0 {
		return "", false
	}
	if owner, ok := s.conns[c]; ok && owner == "" {
		s.pending--
	}
	s.conns[c] = name
	return name, true
}

func (s *Server) logf(msg string, args ...any) {
	if s.Logger != nil {
		s.Logger.Warn(msg, args...)
	}
}

// Serve accepts connections on l until ctx ends or l fails (transient
// errors such as running out of file descriptors are retried with backoff),
// then closes l
// and every open connection and waits for the handlers. It returns nil
// when ctx ended, else the accept error.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	s.mu.Lock()
	if s.Network == "" && s.Address == "" {
		s.Network, s.Address = l.Addr().Network(), l.Addr().String()
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer func() {
		stop()
		_ = l.Close()
		s.closeConns()
		wg.Wait()
	}()
	var delay time.Duration
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if transient(err) {
				if delay == 0 {
					delay = 5 * time.Millisecond
				} else if delay *= 2; delay > time.Second {
					delay = time.Second
				}
				s.logf("accept failed, retrying", "error", err)
				select {
				case <-time.After(delay):
					continue
				case <-ctx.Done():
					return nil
				}
			}
			return fmt.Errorf("hooks: accept: %w", err)
		}
		delay = 0
		wg.Go(func() { s.ServeConn(ctx, c) })
	}
}

// transient reports whether an Accept error is worth retrying.
func transient(err error) bool {
	var ne net.Error
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ECONNABORTED) || (errors.As(err, &ne) && ne.Timeout())
}

func (s *Server) closeConns() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
	}
}

// ServeConn serves one connection and closes it. It is what Serve runs per
// accepted connection; call it directly to serve a connection obtained
// another way, such as one end of a net.Pipe.
//
// A connection must send its request header within [Server.ReadTimeout]
// and at most 4 KiB; more unauthenticated connections than
// [Server.MaxPending] are closed immediately.
func (s *Server) ServeConn(ctx context.Context, c net.Conn) {
	s.mu.Lock()
	limit := s.MaxPending
	if limit <= 0 {
		limit = defaultMaxPending
	}
	if s.conns == nil {
		s.conns = map[net.Conn]string{}
	}
	if s.pending >= limit {
		s.mu.Unlock()
		_ = c.Close()
		return
	}
	s.pending++
	s.conns[c] = ""
	s.mu.Unlock()
	// An idle connection blocks in a read; closing c is what ends it when
	// the caller's ctx does.
	stopClose := context.AfterFunc(ctx, func() { _ = c.Close() })
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		stopClose()
		cancel()
		_ = c.Close()
		s.mu.Lock()
		if owner, ok := s.conns[c]; ok && owner == "" {
			s.pending--
		}
		delete(s.conns, c)
		s.mu.Unlock()
	}()

	_ = c.SetReadDeadline(time.Now().Add(s.readTimeout()))
	r := bufio.NewReader(c)
	line, err := readLineMax(r, maxHeader)
	if err != nil {
		return
	}
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		_ = writeLine(c, response{Error: "malformed request"})
		return
	}
	session, ok := s.authenticate(c, req.Token)
	if !ok {
		_ = writeLine(c, response{Code: codeUnauthorized, Error: "unauthorized"})
		return
	}
	switch req.Kind {
	case kindHook, kindStatus:
		payload, err := readLine(r)
		if err != nil {
			_ = writeLine(c, response{Error: "missing payload"})
			return
		}
		_ = c.SetReadDeadline(time.Time{})
		// The client sends nothing more; a read ending means it went away.
		go func() {
			_, _ = io.Copy(io.Discard, r)
			cancel()
		}()
		if req.Kind == kindHook {
			_ = writeLine(c, s.handleHook(ctx, session, payload))
		} else {
			_ = writeLine(c, s.handleStatus(ctx, session, payload))
		}
	case kindMCP:
		_ = c.SetReadDeadline(time.Time{})
		s.handleMCP(ctx, cancel, session, req.Name, c, r)
	default:
		_ = writeLine(c, response{Error: fmt.Sprintf("unknown kind %q", req.Kind)})
	}
}

// handleHook runs the function for the payload's event. A failing
// PermissionRequest function becomes a deny.
func (s *Server) handleHook(ctx context.Context, session string, payload json.RawMessage) response {
	in, err := ParseHookInput(payload)
	if err != nil {
		return response{Error: err.Error()}
	}
	s.mu.Lock()
	fn := s.hooks[in.Event]
	s.mu.Unlock()
	if fn == nil {
		return response{OK: true}
	}
	hctx, cancel := context.WithTimeout(ctx, s.hookTimeout(in.Event))
	defer cancel()
	out, err := callHook(hctx, fn, session, in)
	if err != nil {
		s.logf("hook failed", "event", string(in.Event), "session", session, "error", err)
		if in.Event == HookPermissionRequest {
			out = DenyPermission("permission hook failed")
		} else {
			return response{Error: "hook failed"}
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return response{Error: "encode output"}
	}
	return response{OK: true, Output: b}
}

// errInternal is what a JSON-RPC client sees of a panicking MCP handler.
var errInternal = errors.New("internal error")

// errPanic wraps a recovered panic of a hook function.
var errPanic = errors.New("hooks: hook panicked")

// callHook calls fn and turns a panic into an error.
func callHook(ctx context.Context, fn HookFunc, session string, in HookInput) (out HookOutput, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errPanic, r)
		}
	}()
	return fn(ctx, session, in)
}

func (s *Server) handleStatus(ctx context.Context, session string, payload json.RawMessage) response {
	s.mu.Lock()
	fn := s.status
	s.mu.Unlock()
	snap, ok := SanitizeStatus(payload)
	if fn == nil || !ok {
		return response{OK: true}
	}
	sctx, cancel := context.WithTimeout(ctx, s.hookTimeout(""))
	defer cancel()
	text, err := callStatus(sctx, fn, session, snap)
	if err != nil {
		s.logf("status function failed", "session", session, "error", err)
		return response{OK: true}
	}
	return response{OK: true, Text: text}
}

// callStatus calls fn and turns a panic into an error.
func callStatus(ctx context.Context, fn StatusFunc, session string, snap StatusSnapshot) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errPanic, r)
		}
	}()
	return fn(ctx, session, snap), nil
}

// callMCP calls h and turns a panic into an error.
func callMCP(ctx context.Context, h MCPSessionHandler, msg json.RawMessage) (resp json.RawMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errPanic, r)
		}
	}()
	return h.HandleMCP(ctx, msg)
}

// handleMCP relays JSON-RPC lines between c and a session handler.
// Messages are handled in arrival order: notifications and "initialize" run
// inline, so a pipelined initialize, initialized, tools/list works, as do
// responses to server-to-client requests; other requests run concurrently
// (at most 32 per connection). When the client
// goes away ctx is canceled before in-flight handlers are awaited.
func (s *Server) handleMCP(ctx context.Context, cancel context.CancelFunc, session, name string, c net.Conn, r *bufio.Reader) {
	s.mu.Lock()
	f := s.mcp[name]
	s.mu.Unlock()
	if f == nil {
		_ = writeLine(c, response{Error: fmt.Sprintf("no MCP server %q", name)})
		return
	}
	ctx = context.WithValue(ctx, sessionKey{}, session)
	var wmu sync.Mutex
	write := func(b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return writeRaw(c, b)
	}
	send := func(_ context.Context, m json.RawMessage) error { return write(m) }
	h, err := f.NewMCPSession(ctx, send)
	if err != nil || h == nil {
		s.logf("mcp session failed", "server", name, "session", session, "error", err)
		_ = writeLine(c, response{Error: "mcp session failed"})
		return
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxInFlightMCP)
	defer func() {
		cancel()
		wg.Wait()
		if cl, ok := h.(io.Closer); ok {
			_ = cl.Close()
		}
	}()
	if writeLine(c, response{OK: true}) != nil {
		return
	}
	for {
		line, err := readLine(r)
		if err != nil {
			cancel()
			return
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		msg := json.RawMessage(line)
		var head struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(msg, &head)
		serve := func() {
			resp, err := callMCP(ctx, h, msg)
			if err != nil {
				if errors.Is(err, errPanic) {
					s.logf("mcp handler failed", "server", name, "session", session, "error", err)
					err = errInternal
				}
				resp = rpcError(msg, err)
			}
			if len(resp) > 0 {
				_ = write(resp)
			}
		}
		// Notifications (including the cancel notification), responses to
		// server-to-client requests (no method) and initialize run inline
		// and never take a slot, so a full set of busy handlers cannot
		// starve the read loop.
		if len(head.ID) == 0 || head.Method == "" || head.Method == "initialize" {
			serve()
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Go(func() {
			defer func() { <-slots }()
			serve()
		})
	}
}

// rpcError answers msg with a JSON-RPC internal error; nil for a
// notification.
func rpcError(msg json.RawMessage, cause error) json.RawMessage {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(msg, &m) != nil || len(m.ID) == 0 {
		return nil
	}
	b, _ := json.Marshal(map[string]any{ //nolint:errchkjson // plain values
		"jsonrpc": "2.0",
		"id":      m.ID,
		"error":   map[string]any{"code": -32603, "message": cause.Error()},
	})
	return b
}
