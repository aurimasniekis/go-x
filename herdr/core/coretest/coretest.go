package coretest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// DefaultLagLimit is how far, in bytes, a reader may fall behind before
// the fake drops what it holds for it, like herdr-core: an attach stream
// then gets a fresh paint, a subscription a missed notification with a
// fresh snapshot.
const DefaultLagLimit = 4 << 20

// Version is the herdr-core version the fake reports in hello unless
// [WithVersion] says otherwise.
const Version = core.SchemaVersion

// Methods returns the methods the fake answers, in the order herdr-core
// lists them. Every other method fails with core.KindUnknownMethod, and
// the Client reports core.ErrUnsupported for its typed wrapper.
func Methods() []string {
	return []string{
		"hello", "terminal.run", "terminal.list", "terminal.get", "terminal.kill",
		"terminal.rm", "terminal.keep", "terminal.label", "terminal.read", "terminal.attach",
		"terminal.send", "terminal.wait", "terminal.keys", "terminal.interrupt", "events.subscribe",
	}
}

// Features returns the protocol features the fake offers by default.
// It does not offer "size_control".
func Features() []string {
	return []string{"framed", "attach", "events", "status", "resize_notifications", "automatic_input"}
}

// Option configures a [Core].
type Option func(*config)

type config struct {
	version  string
	features []string
	without  map[string]bool
	now      func() time.Time
	lag      int
}

// WithVersion sets the version the fake reports in hello; default
// [Version].
func WithVersion(v string) Option { return func(c *config) { c.version = v } }

// WithFeatures replaces the features the fake offers (default
// [Features]), to test code that degrades on an older core with
// Client.Supports. Without "resize_notifications" or "automatic_input",
// attach streams do not negotiate them.
func WithFeatures(features ...string) Option {
	return func(c *config) { c.features = slices.Clone(features) }
}

// WithoutMethods leaves methods out of hello, so the Client's typed
// wrappers for them return core.ErrUnsupported.
func WithoutMethods(methods ...string) Option {
	return func(c *config) {
		for _, m := range methods {
			c.without[m] = true
		}
	}
}

// WithClock sets the clock behind the times the fake reports
// (CreatedMS, FinishedMS, StatusMS). The default is a fixed time,
// 2026-01-01 00:00:00 UTC, so results do not depend on the wall clock.
func WithClock(now func() time.Time) Option { return func(c *config) { c.now = now } }

// WithLagLimit sets how far a reader may fall behind before it gets a
// fresh paint or snapshot instead of the backlog; default
// [DefaultLagLimit].
func WithLagLimit(n int) Option { return func(c *config) { c.lag = n } }

// Core is an in-memory herdr-core that speaks the real framed protocol
// to Clients over in-process pipes. It holds terminals with their
// labels, status records, turn counters, screen text and output, and
// applies what clients do to them: Run creates terminals, Send, Keys,
// Interrupt and attach input are recorded (and handed to [Core.OnInput]),
// Kill finishes, Label and Keep change the record, and subscriptions hear
// every change as events. The test drives the program's side with
// [Core.SetStatus], [Core.SetScreen], [Core.Output] and [Core.Finish].
//
// A Core is safe for concurrent use. Its zero value is not usable; create
// one with [New].
type Core struct {
	tb  testing.TB
	cfg config

	mu      sync.Mutex
	closed  bool
	conns   map[*conn]struct{}
	terms   []*term
	next    int
	seq     uint64
	subs    map[*outStream]struct{}
	changed chan struct{}
	fail    map[string][]*core.Error
	onInput func(Input)
	onRun   func(core.Terminal)
}

// New starts a fake core. The test's cleanup closes it and every
// connection to it.
func New(tb testing.TB, opts ...Option) *Core {
	tb.Helper()
	cfg := config{
		version:  Version,
		features: Features(),
		without:  map[string]bool{},
		now:      func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
		lag:      DefaultLagLimit,
	}
	for _, o := range opts {
		o(&cfg)
	}
	c := &Core{
		tb:      tb,
		cfg:     cfg,
		conns:   map[*conn]struct{}{},
		subs:    map[*outStream]struct{}{},
		changed: make(chan struct{}),
		fail:    map[string][]*core.Error{},
	}
	tb.Cleanup(func() { _ = c.Close() })
	return c
}

// Client connects a new Client to the fake with opts (such as
// core.WithCaller) and closes it in the test's cleanup. It fails the
// test if the hello fails, so call it from the test's goroutine.
func (c *Core) Client(ctx context.Context, opts ...core.Option) *core.Client {
	c.tb.Helper()
	cl, err := core.NewClient(ctx, c.Conn(), opts...) //nolint:contextcheck // the connection outlives ctx: it lasts until the Client or the Core closes
	if err != nil {
		c.tb.Fatalf("coretest: %v", err)
		return nil
	}
	c.tb.Cleanup(func() { _ = cl.Close() })
	return cl
}

// Conn returns the client end of a new connection to the fake, for code
// under test that calls core.NewClient itself. After [Core.Close] the
// connection is closed at once.
func (c *Core) Conn() net.Conn {
	client, server := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	cn := &conn{c: c, nc: server, ctx: ctx, cancel: cancel, chans: map[uint32]*outStream{}, inflight: map[string]context.CancelFunc{}}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		cancel()
		_ = server.Close()
		return client
	}
	c.conns[cn] = struct{}{}
	c.mu.Unlock()
	go cn.serve()
	return client
}

// Close ends every connection, as when the core stops: Clients then see
// core.ErrConnectionLost. Later connections are closed at once. Close is
// idempotent and returns nil.
func (c *Core) Close() error {
	c.mu.Lock()
	c.closed = true
	conns := slices.Collect(maps.Keys(c.conns))
	c.mu.Unlock()
	for _, cn := range conns {
		cn.shutdown()
	}
	return nil
}

// OnInput sets the function called with everything typed into a
// terminal: Send, Keys, Interrupt and bytes written to an attach stream.
// It runs before the fake answers (for Send, before it reports whether
// the program started working), outside the fake's lock, so it may call
// any Core method, for example SetStatus to start and end a turn. nil
// removes it.
func (c *Core) OnInput(fn func(Input)) {
	c.mu.Lock()
	c.onInput = fn
	c.mu.Unlock()
}

// OnRun sets the function called with each terminal that Run creates,
// before the fake answers (and before RunRequest.Wait waits), outside the
// fake's lock. nil removes it.
func (c *Core) OnRun(fn func(core.Terminal)) {
	c.mu.Lock()
	c.onRun = fn
	c.mu.Unlock()
}

// FailNext makes the next call of method fail with err (its Kind,
// Message, Hint and Code, default -32000), before the fake looks at the
// call. Calls queue in order.
func (c *Core) FailNext(method string, err core.Error) {
	c.mu.Lock()
	c.fail[method] = append(c.fail[method], &err)
	c.mu.Unlock()
}

// Input is something typed into a terminal, as [Core.OnInput] sees it.
// Exactly one of Send, Keys (without Interrupt) and Data is set.
type Input struct {
	// Terminal is the terminal's address.
	Terminal string
	// Send is a terminal.send call.
	Send *core.SendRequest
	// Keys are the keys of a terminal.keys call, or the stop key of an
	// interrupt.
	Keys []string
	// Interrupt marks a terminal.interrupt call; Keys holds the stop key.
	Interrupt bool
	// Data is what a viewer wrote to an attach stream.
	Data []byte
	// Automatic marks Data sent with Stream.WriteAutomatic.
	Automatic bool
}

func (c *Core) now() time.Time { return c.cfg.now() }

// notify wakes waits; c.mu must be held.
func (c *Core) notify() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *Core) offers(method string) bool {
	return slices.Contains(Methods(), method) && !c.cfg.without[method]
}

func (c *Core) supports(feature string) bool { return slices.Contains(c.cfg.features, feature) }

// conn is one client connection.
type conn struct {
	c      *Core
	nc     net.Conn
	ctx    context.Context //nolint:containedctx // ends with the connection; cancels its waits
	cancel context.CancelFunc

	wmu  sync.Mutex
	dead bool

	// Guarded by Core.mu.
	nextCh   uint32
	chans    map[uint32]*outStream
	inflight map[string]context.CancelFunc
}

// write writes one frame; c.mu may be held.
func (cn *conn) write(channel uint32, kind byte, payload []byte) {
	b, err := wire.Append(nil, channel, kind, payload)
	if err != nil {
		cn.c.tb.Errorf("coretest: %v", err)
		return
	}
	cn.wmu.Lock()
	defer cn.wmu.Unlock()
	if cn.dead {
		return
	}
	if _, err := cn.nc.Write(b); err != nil {
		cn.dead = true
		_ = cn.nc.Close()
	}
}

func (cn *conn) writeJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		cn.c.tb.Errorf("coretest: %v", err)
		return
	}
	cn.write(0, wire.Data, b)
}

func (cn *conn) reply(id json.RawMessage, result any, err error) {
	if err != nil {
		cn.writeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "error": errorJSON(err)})
		return
	}
	cn.writeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func errorJSON(err error) map[string]any {
	e, ok := err.(*core.Error) //nolint:errorlint // handlers return *core.Error unwrapped
	if !ok {
		e = &core.Error{Kind: core.KindInternal, Message: err.Error()}
	}
	code := e.Code
	if code == 0 {
		code = -32000
	}
	return map[string]any{"code": code, "message": e.Message, "data": map[string]string{"kind": string(e.Kind), "hint": e.Hint}}
}

// shutdown ends the connection and drops its streams.
func (cn *conn) shutdown() {
	cn.cancel()
	cn.wmu.Lock()
	cn.dead = true
	cn.wmu.Unlock()
	_ = cn.nc.Close()
	c := cn.c
	c.mu.Lock()
	delete(c.conns, cn)
	for _, s := range cn.chans {
		s.drop()
	}
	cn.chans = map[uint32]*outStream{}
	c.mu.Unlock()
}

type rpcIn struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (cn *conn) serve() {
	defer cn.shutdown()
	r := bufio.NewReader(cn.nc)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var hello rpcIn
	if json.Unmarshal(line, &hello) != nil {
		return
	}
	var p struct {
		Framed     bool `json:"framed"`
		Generation int  `json:"generation"`
	}
	_ = json.Unmarshal(hello.Params, &p)
	reply := map[string]any{"jsonrpc": "2.0", "id": hello.ID}
	if p.Generation != 0 && p.Generation != core.Generation {
		reply["error"] = errorJSON(&core.Error{Kind: core.KindUnsupportedGeneration, Message: "unsupported generation " + strconv.Itoa(p.Generation)})
	} else {
		methods := []string{}
		for _, m := range Methods() {
			if cn.c.offers(m) {
				methods = append(methods, m)
			}
		}
		reply["result"] = map[string]any{
			"generation": core.Generation, "version": cn.c.cfg.version,
			"core":   map[string]string{"id": "0123456789abcdef0123456789abcdef", "name": "coretest"},
			"framed": p.Framed, "methods": methods, "features": cn.c.cfg.features,
		}
	}
	b, _ := json.Marshal(reply)
	if _, err := cn.nc.Write(append(b, '\n')); err != nil || reply["error"] != nil || !p.Framed {
		return
	}
	for {
		f, err := wire.Read(r)
		if err != nil {
			return
		}
		if f.Channel != 0 {
			cn.c.streamFrame(cn, f)
			continue
		}
		if f.Kind != wire.Data {
			continue
		}
		var m rpcIn
		if json.Unmarshal(f.Payload, &m) != nil {
			continue
		}
		if m.Method == "$/cancelRequest" {
			cn.cancelRequest(m.Params)
			continue
		}
		if len(m.ID) == 0 {
			continue
		}
		ctx, cancel := context.WithCancel(cn.ctx)
		key := string(m.ID)
		cn.c.mu.Lock()
		cn.inflight[key] = cancel
		cn.c.mu.Unlock()
		go func() {
			defer func() {
				cn.c.mu.Lock()
				delete(cn.inflight, key)
				cn.c.mu.Unlock()
				cancel()
			}()
			cn.c.handle(ctx, cn, m)
		}()
	}
}

func (cn *conn) cancelRequest(params json.RawMessage) {
	var p struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	cn.c.mu.Lock()
	cancel := cn.inflight[string(p.ID)]
	cn.c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// errReplied tells handle that the handler wrote its own reply.
var errReplied = errors.New("coretest: replied")
