package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/clock"
)

// Dial returns the client transport for one new session with srv. It runs
// once per session, with a context that lives as long as the session: it is
// canceled when the connect times out or fails, or when the session is
// dropped or closed (never merely because the connect finished), so a
// transport may tie a subprocess or connection to it. [HTTPTransport] is the
// usual result. An
// error it returns is sanitized like any other upstream failure.
type Dial func(ctx context.Context, srv Server) (mcp.Transport, error)

var urlQuery = regexp.MustCompile(`(https?://[^\s"'?#]*)\?[^\s"']*`)

// scrubURLs replaces the query strings of URLs in a log text, which often
// carry credentials, by "?…".
func scrubURLs(s string) string { return urlQuery.ReplaceAllString(s, "$1?…") }

// Defaults of a [Pool].
const (
	DefaultIdle           = 10 * time.Minute
	DefaultMaxSessions    = 256
	DefaultPerServer      = 4
	DefaultMaxResult      = int64(1 << 20)
	DefaultMaxTools       = 500
	DefaultCallTimeout    = 60 * time.Second
	DefaultConnectTimeout = 15 * time.Second

	// MaxArgumentsBytes is the largest tool arguments document [Pool.Call]
	// sends.
	MaxArgumentsBytes = 256 << 10
)

// PoolOption configures [NewPool].
type PoolOption func(*poolConfig)

type poolConfig struct {
	idle           time.Duration
	maxSessions    int
	perServer      int
	maxResult      int64
	maxTools       int
	callTimeout    time.Duration
	connectTimeout time.Duration
	clock          clock.Clock
	log            *slog.Logger
	clientName     string
	clientVersion  string
}

// WithIdleTimeout closes a session after d without calls. Default:
// [DefaultIdle]. d must be positive.
func WithIdleTimeout(d time.Duration) PoolOption { return func(c *poolConfig) { c.idle = d } }

// WithMaxSessions limits the open (and connecting) sessions in the pool;
// beyond it [Pool.Tools] and [Pool.Call] fail with [ErrTooManySessions].
// Default: [DefaultMaxSessions]. n must be positive.
func WithMaxSessions(n int) PoolOption { return func(c *poolConfig) { c.maxSessions = n } }

// WithPerServer limits the concurrent calls to one server, over all owners;
// further calls wait for a slot. [Server.MaxConcurrent] overrides it.
// Default: [DefaultPerServer]. n must be positive.
func WithPerServer(n int) PoolOption { return func(c *poolConfig) { c.perServer = n } }

// WithMaxResult limits a tool result's marshaled JSON to n bytes; a larger
// one fails with [ErrTooLarge]. [Server.MaxResult] overrides it. Default:
// [DefaultMaxResult]. n must be positive.
func WithMaxResult(n int64) PoolOption { return func(c *poolConfig) { c.maxResult = n } }

// WithMaxTools caps the tools listed from one server; the rest are ignored
// and logged. Default: [DefaultMaxTools]. n must be positive.
func WithMaxTools(n int) PoolOption { return func(c *poolConfig) { c.maxTools = n } }

// WithCallTimeout bounds one [Pool.Call], including waiting for a slot and
// connecting. [Server.CallTimeout] overrides it. Default:
// [DefaultCallTimeout]. d must be positive.
func WithCallTimeout(d time.Duration) PoolOption { return func(c *poolConfig) { c.callTimeout = d } }

// WithConnectTimeout bounds opening a session: dialing, initializing and
// listing tools. Default: [DefaultConnectTimeout]. d must be positive.
func WithConnectTimeout(d time.Duration) PoolOption {
	return func(c *poolConfig) { c.connectTimeout = d }
}

// WithClock sets the clock that times idle sessions. Default:
// [clock.System]. c must not be nil.
func WithClock(c clock.Clock) PoolOption { return func(p *poolConfig) { p.clock = c } }

// WithLogger sets the logger that receives raw upstream errors and session
// events. Query strings of URLs in the logged errors are replaced by "?…",
// but errors from a custom [Dial] function are otherwise logged as they are.
// Default: none; the pool logs nothing.
func WithLogger(l *slog.Logger) PoolOption { return func(c *poolConfig) { c.log = l } }

// WithClientInfo sets the name and version the pool announces to upstream
// servers. Default: "mcpclient" and "v0".
func WithClientInfo(name, version string) PoolOption {
	return func(c *poolConfig) { c.clientName, c.clientVersion = name, version }
}

// Pool keeps MCP client sessions, one per [Key] (owner and server), and
// calls tools through them. Concurrent first uses of a key share one connect
// attempt (a caller that gives up does not cancel it for the others); a
// session closes after the idle timeout, when a call fails in a way that may
// have broken it, when the server's [Server.Revision] changes, or through
// [Pool.CloseWhere] and [Pool.Close]. Calls to one server are limited to a
// number of concurrent slots, tool lists and results are capped, and every
// upstream failure is returned as a sanitized [*Error].
//
// The client declares no capabilities, so an upstream server cannot ask for
// sampling, elicitation or roots. Authorization (which owner may use which
// server or tool) is the caller's business.
//
// Callers must pass the latest [Server] on every call: a call whose
// [Server.Revision] differs from the open session's closes and replaces it,
// in either direction, so two callers with different revisions for one key
// keep replacing each other's session.
//
// A Pool is safe for concurrent use. Create it with [NewPool]; it must not
// be copied.
type Pool struct {
	dial Dial
	cfg  poolConfig
	log  *slog.Logger

	mu       sync.Mutex
	closed   bool
	sessions map[Key]*session
	slots    map[string]*slotSet
	wg       sync.WaitGroup
}

// slotSet counts the calls holding slots of one server; guarded by Pool.mu.
// wake is closed (and replaced) whenever a slot is released.
type slotSet struct {
	used int
	wake chan struct{}
}

// session is one upstream session. Fields after ready are written once
// before ready closes; the counters are guarded by Pool.mu.
type session struct {
	key      Key
	slug     string
	revision string
	ready    chan struct{}
	cancel   context.CancelFunc // ends the session's context: dropped or connect failed
	done     chan struct{}      // closed when the session is dropped

	tr    mcp.Transport
	cs    *mcp.ClientSession
	tools map[string]*mcp.Tool
	list  []Tool
	err   error

	users    sync.WaitGroup // callers holding the session
	inflight int
	last     time.Time
}

// NewPool returns a pool that opens sessions with dial. It fails with
// [ErrInvalidOption] for a nil dial function, a non-positive limit or a nil
// clock.
func NewPool(dial Dial, opts ...PoolOption) (*Pool, error) {
	cfg := poolConfig{
		idle: DefaultIdle, maxSessions: DefaultMaxSessions, perServer: DefaultPerServer, maxResult: DefaultMaxResult,
		maxTools: DefaultMaxTools, callTimeout: DefaultCallTimeout, connectTimeout: DefaultConnectTimeout,
		clock: clock.System(), clientName: "mcpclient", clientVersion: "v0",
	}
	for _, o := range opts {
		o(&cfg)
	}
	switch {
	case dial == nil:
		return nil, fmt.Errorf("%w: nil dial function", ErrInvalidOption)
	case cfg.idle <= 0, cfg.maxSessions <= 0, cfg.perServer <= 0, cfg.maxResult <= 0, cfg.maxTools <= 0, cfg.callTimeout <= 0, cfg.connectTimeout <= 0:
		return nil, fmt.Errorf("%w: limits and timeouts must be positive", ErrInvalidOption)
	case cfg.clock == nil:
		return nil, fmt.Errorf("%w: nil clock", ErrInvalidOption)
	}
	log := cfg.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Pool{dial: dial, cfg: cfg, log: log, sessions: map[Key]*session{}, slots: map[string]*slotSet{}}, nil
}

// Tools returns the tools srv offers to owner, sorted by name and at most
// [WithMaxTools] long, opening the session if needed. The list is read when
// the session opens; close the session to refresh it.
//
// It fails with [ErrInvalidServer], [ErrClosed], [ErrTooManySessions] or a
// sanitized [*Error] ([ErrDenied], [ErrTimeout], [ErrUnavailable],
// [ErrRejected], [ErrTooLarge]); a canceled ctx returns its own error.
func (p *Pool) Tools(ctx context.Context, owner string, srv Server) ([]Tool, error) {
	s, err := p.acquire(ctx, owner, srv)
	if err != nil {
		return nil, err
	}
	defer p.release(s)
	return append([]Tool(nil), s.list...), nil
}

// Call runs the tool name (its own name, see [SplitName] for namespaced
// ones) on srv for owner with args, a JSON document or empty for none.
//
// The call waits for one of the server's concurrent slots, opens the session
// if needed and is bounded by the call timeout. A tool that runs and
// reports failure returns a [Result] with IsError set. A transport failure
// or timeout also drops the session, so the next call reconnects. Errors are
// those of [Pool.Tools] plus [ErrBusy] (no slot before ctx or the timeout
// ended), [ErrUnknownTool], [ErrInvalidArguments] and [ErrTooLarge] for a
// result over the limit.
func (p *Pool) Call(ctx context.Context, owner string, srv Server, name string, args json.RawMessage) (*Result, error) {
	if srv.ID == "" {
		return nil, ErrInvalidServer
	}
	slug := srv.slug()
	if len(args) > MaxArgumentsBytes {
		return nil, newError(ErrInvalidArguments, slug, "arguments larger than %d bytes", MaxArgumentsBytes)
	}
	if len(args) > 0 && !json.Valid(args) {
		return nil, newError(ErrInvalidArguments, slug, "arguments are not valid JSON")
	}
	timeout := p.cfg.callTimeout
	if srv.CallTimeout > 0 {
		timeout = srv.CallTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	release, err := p.slot(ctx, srv)
	if err != nil {
		return nil, err
	}
	defer release()
	s, err := p.acquire(ctx, owner, srv)
	if err != nil {
		return nil, err
	}
	defer p.release(s)
	if _, ok := s.tools[name]; !ok {
		return nil, newError(ErrUnknownTool, slug, "it does not offer the tool %.64q", name)
	}
	var a any
	if len(args) > 0 {
		a = args
	}
	res, err := s.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: a})
	if err != nil {
		if _, ok := answered(err); !ok {
			p.drop(s)
		}
		p.log.Warn("mcp call failed", slog.String("server", slug), slog.String("tool", name), slog.String("error", scrubURLs(err.Error())))
		return nil, sanitize(ctx, slug, s.classify(err))
	}
	out, err := json.Marshal(res)
	if err != nil {
		return nil, newError(ErrUnavailable, slug, "the result cannot be encoded")
	}
	limit := p.cfg.maxResult
	if srv.MaxResult > 0 {
		limit = srv.MaxResult
	}
	if int64(len(out)) > limit {
		return nil, newError(ErrTooLarge, slug, "the result (%d bytes) is larger than the %d bytes allowed", len(out), limit)
	}
	return &Result{IsError: res.IsError, JSON: out}, nil
}

// CloseWhere closes the sessions whose key match reports true. Sessions with
// calls in flight close when those calls return. It does not wait for the
// closes; [Pool.Close] does.
func (p *Pool) CloseWhere(match func(Key) bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, s := range p.sessions {
		if match(k) {
			p.dropLocked(s)
		}
	}
}

// Sessions returns the number of open and connecting sessions.
func (p *Pool) Sessions() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sessions)
}

// Close closes every session, waits until they are closed and makes the pool
// refuse further use with [ErrClosed]. It is idempotent and safe on a nil
// pool, and does not wait for a connect that is still dialing longer than
// its cancellation takes.
// Like other lifecycle methods it takes no context: closing a session is
// bounded by the transport.
func (p *Pool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	for _, s := range p.sessions {
		p.dropLocked(s)
	}
	p.mu.Unlock()
	p.wg.Wait()
}

// acquire returns the key's session, connecting on first use, with the
// caller registered as a user so idle close and dropping wait for it.
func (p *Pool) acquire(ctx context.Context, owner string, srv Server) (*session, error) {
	if srv.ID == "" {
		return nil, ErrInvalidServer
	}
	slug := srv.slug()
	key := Key{Owner: owner, Server: srv.ID}
	for range 3 {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrClosed
		}
		s, ok := p.sessions[key]
		if ok && s.revision != srv.Revision {
			p.dropLocked(s)
			ok = false
		}
		if !ok {
			if len(p.sessions) >= p.cfg.maxSessions {
				p.mu.Unlock()
				return nil, newError(ErrTooManySessions, slug, "too many open upstream sessions; retry later")
			}
			s = p.startLocked(ctx, key, srv)
		}
		p.mu.Unlock()
		select {
		case <-s.ready:
		case <-ctx.Done():
			return nil, sanitize(ctx, slug, ctx.Err())
		}
		if s.err != nil {
			return nil, s.err
		}
		p.mu.Lock()
		if p.sessions[key] == s {
			s.users.Add(1)
			s.inflight++
			p.mu.Unlock()
			return s, nil
		}
		p.mu.Unlock()
	}
	return nil, newError(ErrUnavailable, slug, "the upstream session kept closing")
}

func (p *Pool) release(s *session) {
	p.mu.Lock()
	s.inflight--
	s.last = p.cfg.clock.Now()
	p.mu.Unlock()
	s.users.Done()
}

// startLocked registers a connecting session and starts its connect, which
// does not depend on the first caller's cancellation.
func (p *Pool) startLocked(ctx context.Context, key Key, srv Server) *session {
	lctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &session{key: key, slug: srv.slug(), revision: srv.Revision, ready: make(chan struct{}), cancel: cancel, done: make(chan struct{}), last: p.cfg.clock.Now()}
	p.sessions[key] = s
	p.wg.Add(1)
	go p.connect(lctx, s, srv)
	return s
}

// connect opens the session. The connect timeout cancels the session's
// context, which also ends the dial, the handshake and the tool listing; a
// successful connect leaves the context alive until the session is dropped.
func (p *Pool) connect(lctx context.Context, s *session, srv Server) {
	defer p.wg.Done()
	var timedOut atomic.Bool
	opened := make(chan struct{})
	go func() {
		select {
		case <-p.cfg.clock.After(p.cfg.connectTimeout):
			timedOut.Store(true)
			s.cancel()
		case <-opened:
		}
	}()
	cs, tools, list, err := p.open(lctx, s, srv)
	close(opened)
	if timedOut.Load() {
		if cs != nil {
			_ = cs.Close()
			cs = nil
		}
		err = context.DeadlineExceeded
	}
	p.mu.Lock()
	s.cs, s.tools, s.list = cs, tools, list
	live := p.sessions[s.key] == s
	if err != nil {
		p.log.Warn("mcp connect failed", slog.String("server", s.slug), slog.String("error", scrubURLs(err.Error())))
		switch {
		case !live && !timedOut.Load() && p.closed:
			s.err = ErrClosed
		case !live && !timedOut.Load():
			s.err = newError(ErrUnavailable, s.slug, "the upstream session was closed while connecting")
		default:
			// The connect's own context is not the caller's: a cancellation
			// here is never the caller's.
			s.err = sanitize(context.WithoutCancel(lctx), s.slug, err)
		}
		s.cancel()
		if live {
			delete(p.sessions, s.key)
		}
	} else if live {
		p.wg.Add(1)
		go p.watch(s)
	}
	p.mu.Unlock()
	close(s.ready)
}

// open dials, initializes the session and lists the tools.
func (p *Pool) open(ctx context.Context, s *session, srv Server) (*mcp.ClientSession, map[string]*mcp.Tool, []Tool, error) {
	tr, err := p.dial(ctx, srv)
	if err != nil {
		return nil, nil, nil, err
	}
	s.tr = tr
	c := mcp.NewClient(&mcp.Implementation{Name: p.cfg.clientName, Version: p.cfg.clientVersion}, nil)
	cs, err := c.Connect(ctx, tr, nil)
	if err != nil {
		return nil, nil, nil, s.classify(err)
	}
	tools := map[string]*mcp.Tool{}
	var list []Tool
	seen := 0
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			_ = cs.Close()
			return nil, nil, nil, s.classify(err)
		}
		// Every listed entry counts, so a server repeating one name cannot
		// keep the listing going.
		if seen >= p.cfg.maxTools {
			p.log.Warn("mcp tool list capped", slog.String("server", s.slug), slog.Int("max", p.cfg.maxTools))
			break
		}
		seen++
		if _, dup := tools[t.Name]; dup {
			continue
		}
		schema, err := json.Marshal(t.InputSchema)
		if err != nil {
			continue
		}
		tools[t.Name] = t
		list = append(list, Tool{
			Server: s.slug, Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: schema,
			ReadOnly: t.Annotations != nil && t.Annotations.ReadOnlyHint,
		})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return cs, tools, list, nil
}

// classify marks err as [ErrTooLarge] when the session's transport saw a
// response body over its limit, which the SDK reports as a plain failure.
// The transport's flag is cleared by reading it, so it explains one failure.
func (s *session) classify(err error) error {
	if t, ok := s.tr.(interface{ takeLimitHit() bool }); ok && t.takeLimitHit() {
		return fmt.Errorf("%w: %w", ErrTooLarge, err)
	}
	return err
}

// watch closes the session once it has been idle for the idle timeout on
// the pool's clock.
func (p *Pool) watch(s *session) {
	defer p.wg.Done()
	wait := p.cfg.idle
	for {
		select {
		case <-s.done:
			return
		case <-p.cfg.clock.After(wait):
		}
		p.mu.Lock()
		idle := p.cfg.clock.Now().Sub(s.last)
		if s.inflight == 0 && idle >= p.cfg.idle {
			p.log.Debug("mcp session idle", slog.String("server", s.slug))
			p.dropLocked(s)
			p.mu.Unlock()
			return
		}
		wait = p.cfg.idle
		if s.inflight == 0 {
			wait = p.cfg.idle - idle
		}
		p.mu.Unlock()
	}
}

func (p *Pool) drop(s *session) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropLocked(s)
}

// dropLocked forgets a session and closes it in the background once its
// callers are done (Close may wait on the network). A session already
// forgotten is left alone.
func (p *Pool) dropLocked(s *session) {
	if p.sessions[s.key] != s {
		return
	}
	delete(p.sessions, s.key)
	close(s.done)
	s.cancel()
	p.wg.Go(func() {
		<-s.ready
		s.users.Wait()
		if s.cs != nil {
			_ = s.cs.Close()
		}
	})
}

// slot takes one of the server's concurrent call slots.
func (p *Pool) slot(ctx context.Context, srv Server) (func(), error) {
	if srv.ID == "" {
		return nil, ErrInvalidServer
	}
	size := p.cfg.perServer
	if srv.MaxConcurrent > 0 {
		size = srv.MaxConcurrent
	}
	for {
		p.mu.Lock()
		ss, ok := p.slots[srv.ID]
		if !ok {
			ss = &slotSet{wake: make(chan struct{})}
			p.slots[srv.ID] = ss
		}
		if ss.used < size {
			ss.used++
			p.mu.Unlock()
			return func() { p.releaseSlot(srv.ID, ss) }, nil
		}
		wake := ss.wake
		p.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, fmt.Errorf("mcpclient: %s: %w", srv.slug(), ctx.Err())
			}
			return nil, newError(ErrBusy, srv.slug(), "it is at its limit of %d concurrent calls; retry later", size)
		}
	}
}

// releaseSlot returns a slot, wakes the waiters and forgets the server's
// entry once no call holds a slot, so the map does not grow with the servers
// seen.
func (p *Pool) releaseSlot(id string, ss *slotSet) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ss.used--
	close(ss.wake)
	ss.wake = make(chan struct{})
	if ss.used == 0 && p.slots[id] == ss {
		delete(p.slots, id)
	}
}
