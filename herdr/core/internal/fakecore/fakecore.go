// Package fakecore is a scripted herdr-core for tests: it answers the plain
// hello line, switches to framed mode and then hands every JSON-RPC message
// to a handler or a queue, so a test decides each reply and can push frames
// on any channel right after it.
package fakecore

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// Hello configures the fake's answer to hello.
type Hello struct {
	// Version is the reported core version; default "0.1.23".
	Version string
	// Generation is the reported protocol generation; default 1.
	Generation int
	// Methods lists the offered methods; nil means Methods().
	Methods []string
	// Features lists the offered features; nil means Features().
	Features []string
	// NotFramed answers framed: false.
	NotFramed bool
	// Error, when set, refuses the hello.
	Error *RPCError
	// Raw, when set, is written instead of a reply line.
	Raw string
}

// RPCError is an error reply.
type RPCError struct {
	Code    int
	Kind    string
	Message string
	Hint    string
}

// Request is one JSON-RPC message the client sent on channel 0.
type Request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// Handler answers a request inside the fake's reader. It returns false to
// queue the request on Requests instead.
type Handler func(c *Core, r Request) bool

// Core is a running fake. Its methods are safe for concurrent use.
type Core struct {
	conn    net.Conn
	r       *bufio.Reader
	handler Handler

	wmu sync.Mutex

	// HelloParams receives the params of the client's hello.
	HelloParams chan json.RawMessage

	requests chan Request
	frames   chan wire.Frame
	done     chan struct{}
}

// Methods returns every method herdr-core 0.1.23 offers, released and
// unreleased.
func Methods() []string {
	return []string{
		"hello", "server.status", "server.stop", "server.restart",
		"network.status", "network.leave", "network.login.start", "network.login.wait",
		"network.login.cancel", "network.invite.create", "network.invite.list",
		"network.invite.cancel", "network.relays",
		"terminal.run", "templates.list", "terminal.list", "terminal.get", "terminal.kill",
		"terminal.rm", "terminal.keep", "terminal.label", "terminal.read", "terminal.attach",
		"terminal.send", "terminal.wait", "terminal.keys", "terminal.interrupt", "terminal.put",
		"terminal.put_begin", "terminal.put_chunk", "terminal.put_finish", "terminal.put_abort",
		"machine.exec", "file.read", "file.write", "file.edit", "doc.get", "doc.set",
		"events.subscribe", "machine.add", "machine.list", "machine.connect", "machine.rename",
		"machine.rm", "machine.access", "machine.block", "rpc.discover",
	}
}

// Features returns every feature herdr-core 0.1.23 offers.
func Features() []string {
	return []string{
		"framed", "attach", "events", "status", "shell", "resize_notifications",
		"automatic_input", "size_control", "restart_environment", "put_chunks", "network",
	}
}

// Serve runs a fake core on conn. h may be nil: every request then goes to
// Requests.
func Serve(conn net.Conn, hello Hello, h Handler) *Core {
	c := &Core{
		conn:        conn,
		r:           bufio.NewReader(conn),
		handler:     h,
		HelloParams: make(chan json.RawMessage, 1),
		requests:    make(chan Request, 1024),
		frames:      make(chan wire.Frame, 1024),
		done:        make(chan struct{}),
	}
	go c.serve(hello)
	return c
}

// Pipe connects a new fake core to the returned client end of a net.Pipe.
func Pipe(hello Hello, h Handler) (net.Conn, *Core) {
	client, server := net.Pipe()
	return client, Serve(server, hello, h)
}

// Requests delivers the requests no handler took, in order.
func (c *Core) Requests() <-chan Request { return c.requests }

// Frames delivers every frame the client sent on channels other than 0,
// and non-DATA frames on channel 0, in order.
func (c *Core) Frames() <-chan wire.Frame { return c.frames }

// Done is closed once the fake has stopped reading.
func (c *Core) Done() <-chan struct{} { return c.done }

// Close closes the connection.
func (c *Core) Close() error {
	if err := c.conn.Close(); err != nil {
		return fmt.Errorf("fakecore: %w", err)
	}
	return nil
}

func (c *Core) serve(hello Hello) {
	defer close(c.done)
	defer close(c.requests)
	defer close(c.frames)
	line, err := c.r.ReadBytes('\n')
	if err != nil {
		return
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return
	}
	c.HelloParams <- req.Params
	if hello.Raw != "" {
		_, _ = io.WriteString(c.conn, hello.Raw)
		_ = c.conn.Close()
		return
	}
	reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if hello.Error != nil {
		reply["error"] = errorJSON(hello.Error)
	} else {
		reply["result"] = helloResult(hello, req.Params)
	}
	b, _ := json.Marshal(reply)
	if _, err := c.conn.Write(append(b, '\n')); err != nil {
		return
	}
	if hello.Error != nil || hello.NotFramed {
		_, _ = io.Copy(io.Discard, c.r)
		return
	}
	for {
		f, err := wire.Read(c.r)
		if err != nil {
			return
		}
		if f.Channel != 0 || f.Kind != wire.Data {
			c.frames <- f
			continue
		}
		var r Request
		if err := json.Unmarshal(f.Payload, &r); err != nil {
			continue
		}
		if c.handler != nil && c.handler(c, r) {
			continue
		}
		c.requests <- r
	}
}

func helloResult(h Hello, params json.RawMessage) map[string]any {
	var p struct {
		Framed bool `json:"framed"`
	}
	_ = json.Unmarshal(params, &p)
	version := h.Version
	if version == "" {
		version = "0.1.23"
	}
	gen := h.Generation
	if gen == 0 {
		gen = 1
	}
	methods := h.Methods
	if methods == nil {
		methods = Methods()
	}
	features := h.Features
	if features == nil {
		features = Features()
	}
	return map[string]any{
		"generation": gen,
		"version":    version,
		"core":       map[string]string{"id": "0123456789abcdef0123456789abcdef", "name": "fake"},
		"framed":     p.Framed && !h.NotFramed,
		"methods":    methods,
		"features":   features,
	}
}

func errorJSON(e *RPCError) map[string]any {
	code := e.Code
	if code == 0 {
		code = -32000
	}
	return map[string]any{
		"code":    code,
		"message": e.Message,
		"data":    map[string]string{"kind": e.Kind, "hint": e.Hint},
	}
}

// ErrClosed reports a write after the connection closed.
var ErrClosed = errors.New("fakecore: closed")

// Send writes one frame.
func (c *Core) Send(channel uint32, kind byte, payload []byte) error {
	b, err := wire.Append(nil, channel, kind, payload)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, err := c.conn.Write(b); err != nil {
		return fmt.Errorf("%w: %w", ErrClosed, err)
	}
	return nil
}

// SendJSON writes v as a DATA frame on channel 0.
func (c *Core) SendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("fakecore: %w", err)
	}
	return c.Send(0, wire.Data, b)
}

// Reply answers r with result.
func (c *Core) Reply(r Request, result any) error {
	return c.SendJSON(map[string]any{"jsonrpc": "2.0", "id": r.ID, "result": result})
}

// ReplyError answers r with an error.
func (c *Core) ReplyError(r Request, e RPCError) error {
	return c.SendJSON(map[string]any{"jsonrpc": "2.0", "id": r.ID, "error": errorJSON(&e)})
}

// Event writes one event notification line on an event channel.
func (c *Core) Event(channel uint32, method string, params any) error {
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return fmt.Errorf("fakecore: %w", err)
	}
	return c.Send(channel, wire.Data, append(b, '\n'))
}
