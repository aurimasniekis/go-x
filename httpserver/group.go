package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

var (
	// ErrStarted is returned by [Group.Listen] and [Group.Run] once Run has
	// been called: a group runs once.
	ErrStarted = errors.New("httpserver: group already started")
	// ErrNoServers is returned by [Group.Listen] and [Group.Run] for a group
	// with no servers.
	ErrNoServers = errors.New("httpserver: group has no servers")
	// ErrDraining is the [context.Cause] of a [StreamContext] that was
	// canceled because its group started to shut down.
	ErrDraining = errors.New("httpserver: group is draining")
)

// Operations reported in [ServerError.Op].
const (
	OpListen   = "listen"
	OpServe    = "serve"
	OpShutdown = "shutdown"
)

// ServerError reports which server of a [Group] failed and in which step.
// Err is the underlying error: a net error for [OpListen], the error Serve
// returned for [OpServe], and [context.DeadlineExceeded] when graceful
// shutdown ran out of time for [OpShutdown].
type ServerError struct {
	// Server is the name the server was added under.
	Server string
	// Op is [OpListen], [OpServe] or [OpShutdown].
	Op string
	// Err is the underlying error.
	Err error
}

// Error returns "httpserver: <op> <server>: <err>".
func (e *ServerError) Error() string {
	return "httpserver: " + e.Op + " " + strconv.Quote(e.Server) + ": " + e.Err.Error()
}

// Unwrap returns the underlying error.
func (e *ServerError) Unwrap() error { return e.Err }

// Group runs several [http.Server] values as one unit: it binds all of their
// listeners, serves them together, and when its context ends or any server
// stops, shuts every server down gracefully within one deadline.
//
// The zero Group is ready to use. Add servers, optionally call
// [Group.Listen] to bind them (to learn their addresses or fail early on a
// taken port), then call [Group.Run] once.
//
// A Group is safe for concurrent use; it must not be copied after first
// use. Run wraps the BaseContext and ConnState of every server it
// runs (see [Group.Run]).
type Group struct {
	// ShutdownTimeout bounds graceful shutdown: how long Run waits for
	// in-flight requests to finish before it cancels their contexts and
	// closes their connections. Zero means [DefaultShutdownTimeout]; a
	// negative value waits without limit.
	ShutdownTimeout time.Duration

	// Logger, when set, receives one Info record per server when it starts
	// serving and one when shutdown begins. When nil the group is silent.
	Logger *slog.Logger

	mu      sync.Mutex
	members []*member
	started bool
}

type member struct {
	name string
	srv  *http.Server
	ln   net.Listener
}

// Add registers srv under name. The group binds srv.Addr when it listens
// (empty means ":http", or ":https" when srv.TLSConfig is set). A server
// with a TLSConfig is served with TLS; the config must carry the
// certificate.
//
// Add panics, as a programmer error, if name is empty or already used, if
// srv is nil, or if [Group.Run] has been called.
func (g *Group) Add(name string, srv *http.Server) {
	g.add(name, srv, nil)
}

// AddListener registers srv under name to serve on ln, a listener the caller
// has already bound (for example one inherited through socket activation, or
// one built on [net.Pipe] in tests). srv.Addr is not used. The group closes
// ln when the server stops, or when Run fails to start; until Run has been
// called the group never closes ln, so a caller that abandons the group
// before running it must close ln itself.
//
// AddListener panics under the same conditions as [Group.Add], and if ln is
// nil.
func (g *Group) AddListener(name string, srv *http.Server, ln net.Listener) {
	if ln == nil {
		panic("httpserver: AddListener with a nil listener")
	}
	g.add(name, srv, ln)
}

func (g *Group) add(name string, srv *http.Server, ln net.Listener) {
	if name == "" {
		panic("httpserver: Add with an empty name")
	}
	if srv == nil {
		panic("httpserver: Add with a nil server")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started {
		panic("httpserver: Add after Run")
	}
	if slices.ContainsFunc(g.members, func(m *member) bool { return m.name == name }) {
		panic("httpserver: Add with duplicate name " + strconv.Quote(name))
	}
	g.members = append(g.members, &member{name: name, srv: srv, ln: ln})
}

// Listen binds a TCP listener for every added server that has none yet, so
// that a taken port fails before anything serves and so that
// [Group.Addr] can report ports chosen by the system (":0"). Run calls it
// for any server still unbound, so calling it first is optional.
//
// If one address cannot be bound, Listen closes the listeners it bound in
// this call and returns a [*ServerError] with Op [OpListen]. It returns
// [ErrNoServers] for an empty group and [ErrStarted] after Run.
//
// The bound listeners stay open until Run returns. A Group has no Close, so
// a Group whose Listen succeeded should be run: otherwise its ports stay
// bound until nothing references the Group anymore.
func (g *Group) Listen(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started {
		return ErrStarted
	}
	return g.bindLocked(ctx)
}

func (g *Group) bindLocked(ctx context.Context) error {
	if len(g.members) == 0 {
		return ErrNoServers
	}
	var bound []*member
	for _, m := range g.members {
		if m.ln != nil {
			continue
		}
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "tcp", listenAddr(m.srv))
		if err != nil {
			for _, b := range bound {
				_ = b.ln.Close()
				b.ln = nil
			}
			return &ServerError{Server: m.name, Op: OpListen, Err: err}
		}
		m.ln = ln
		bound = append(bound, m)
	}
	return nil
}

func listenAddr(srv *http.Server) string {
	switch {
	case srv.Addr != "":
		return srv.Addr
	case srv.TLSConfig != nil:
		return ":https"
	default:
		return ":http"
	}
}

// Addr returns the address the named server's listener is bound to, or nil
// if no server has that name or it is not bound yet. After [Group.Listen]
// it reports the actual port of an ":0" address.
func (g *Group) Addr(name string) net.Addr {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, m := range g.members {
		if m.name == name && m.ln != nil {
			return m.ln.Addr()
		}
	}
	return nil
}

// Run binds any server not yet bound, serves every server, and blocks until
// ctx ends or any server stops serving (it fails, or someone calls its
// Shutdown or Close). Then it shuts all servers down:
//
//  1. The channel returned by [Draining] for request contexts closes and
//     every [StreamContext] is canceled, so long-lived handlers (streams,
//     long polls) can finish early.
//  2. Connections that have not yet sent a whole request header (a browser's
//     spare connection, for example) are closed.
//  3. Every server's Shutdown runs at once: listeners close and Run waits
//     for in-flight requests, for up to [Group.ShutdownTimeout].
//  4. If that time runs out, the request contexts are canceled and the
//     remaining connections closed.
//
// Step 2 also closes a connection that is partway through sending its first
// request header. net/http does not serve a request whose header completes
// after Shutdown begins, so no response is lost by closing it early. A
// ConnState hook set on a server before Run is still called.
//
// Request contexts derive from the server's BaseContext. Run sets it to a
// context that keeps ctx's values but is canceled only in step 4 or when
// Run returns, so a canceled ctx does not abort requests that are still
// draining. If a server already has a BaseContext, Run composes with it
// instead of replacing it: request contexts derive from the context it
// returns, additionally see ctx's values (its own values win) and the
// [Draining] channel, and are canceled in step 4 or when Run returns, as
// well as whenever the server's own context ends.
//
// Run returns nil after a clean shutdown triggered by ctx or by a server's
// own Shutdown. Otherwise it returns every failure joined with
// [errors.Join], each a [*ServerError]: a listen error (no server was
// started and every listener is closed), serve errors, and shutdown
// timeouts. It returns [ErrNoServers] for an empty group and [ErrStarted]
// when called again.
func (g *Group) Run(ctx context.Context) error {
	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return ErrStarted
	}
	if err := g.bindLocked(ctx); err != nil {
		if len(g.members) > 0 {
			g.started = true
			g.closeListenersLocked()
		}
		g.mu.Unlock()
		return err
	}
	g.started = true
	members := slices.Clone(g.members)
	g.mu.Unlock()
	return g.run(ctx, members)
}

func (g *Group) closeListenersLocked() {
	for _, m := range g.members {
		if m.ln != nil {
			_ = m.ln.Close()
		}
	}
}

func (g *Group) run(ctx context.Context, members []*member) error {
	drain, startDrain := context.WithCancel(context.WithoutCancel(ctx))
	defer startDrain()
	base, cancelBase := context.WithCancel(
		context.WithValue(context.WithoutCancel(ctx), drainKey{}, drain))
	defer cancelBase()

	errc := make(chan stopped, len(members))
	trackers := make([]*connTracker, len(members))
	for i, m := range members {
		m.srv.BaseContext = composeBase(base, m.srv.BaseContext)
		trackers[i] = &connTracker{}
		trackers[i].install(m.srv)
		if g.Logger != nil {
			g.Logger.InfoContext(ctx, "http server serving",
				slog.String("server", m.name), slog.String("addr", m.ln.Addr().String()),
				slog.Bool("tls", m.srv.TLSConfig != nil))
		}
		go func() { errc <- serve(m) }()
	}

	var errs []error
	closeErrs := make(map[*member]error, len(members))
	record := func(s stopped) {
		if s.err != nil {
			errs = append(errs, s.err)
		} else if s.closeErr != nil {
			closeErrs[s.m] = s.closeErr
		}
	}
	pending := len(members)
	select {
	case <-ctx.Done():
	case s := <-errc:
		pending--
		record(s)
	}

	startDrain()
	if g.Logger != nil {
		g.Logger.InfoContext(ctx, "http servers shutting down", slog.Int("servers", len(members)))
	}
	for _, t := range trackers {
		t.drain()
	}
	shutdownErrs := g.shutdown(ctx, members, cancelBase)
	for ; pending > 0; pending-- {
		record(<-errc)
	}
	// Shutdown only sees a listener's close error when Serve has registered
	// the listener by then. If Shutdown won that race, Serve closed the
	// listener itself on its way out and the error would be lost, so report
	// it here, unless Shutdown already reported a failure for that server.
	for i, m := range members {
		if shutdownErrs[i] == nil && closeErrs[m] != nil {
			shutdownErrs[i] = &ServerError{Server: m.name, Op: OpShutdown, Err: closeErrs[m]}
		}
	}
	errs = append(errs, shutdownErrs...)
	return errors.Join(errs...)
}

// stopped is what one server's serve goroutine reports. err is a failure of
// Serve; closeErr is the error from closing the listener after a stop caused
// by Shutdown or Close.
type stopped struct {
	m        *member
	err      error
	closeErr error
}

// onceCloseListener closes the wrapped listener once and returns that
// result from every Close, so the error survives however many parties
// (Serve, Shutdown, serve) close it.
type onceCloseListener struct {
	net.Listener
	once sync.Once
	err  error
}

// Close closes the wrapped listener on the first call and returns that
// call's error on every call.
func (l *onceCloseListener) Close() error {
	l.once.Do(func() { l.err = l.Listener.Close() })
	return l.err
}

// serve runs one server on its listener and reports a stop caused by
// Shutdown or Close as nil.
func serve(m *member) stopped {
	ln := &onceCloseListener{Listener: m.ln}
	var err error
	if m.srv.TLSConfig != nil {
		err = m.srv.ServeTLS(ln, "", "")
	} else {
		err = m.srv.Serve(ln)
	}
	closeErr := ln.Close() // ServeTLS can fail before Serve takes ownership of ln.
	if errors.Is(err, http.ErrServerClosed) {
		return stopped{m: m, closeErr: closeErr}
	}
	return stopped{m: m, err: &ServerError{Server: m.name, Op: OpServe, Err: err}}
}

// shutdown shuts every server down at once within the group's timeout. When
// a server runs out of time, it cancels the request contexts and closes the
// server's remaining connections.
func (g *Group) shutdown(ctx context.Context, members []*member, cancelBase context.CancelFunc) []error {
	sctx := context.WithoutCancel(ctx)
	if d := g.shutdownTimeout(); d > 0 {
		var cancel context.CancelFunc
		sctx, cancel = context.WithTimeout(sctx, d)
		defer cancel()
	}
	errs := make([]error, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			if err := m.srv.Shutdown(sctx); err != nil {
				// Only a timeout cancels the request contexts: any other
				// failure of this server must not cut short the requests
				// other servers are still draining.
				if errors.Is(err, context.DeadlineExceeded) {
					cancelBase()
				}
				_ = m.srv.Close()
				errs[i] = &ServerError{Server: m.name, Op: OpShutdown, Err: err}
			}
		})
	}
	wg.Wait()
	return errs
}

func (g *Group) shutdownTimeout() time.Duration {
	switch {
	case g.ShutdownTimeout == 0:
		return DefaultShutdownTimeout
	case g.ShutdownTimeout < 0:
		return 0
	default:
		return g.ShutdownTimeout
	}
}

// composeBase returns a BaseContext func that derives from the server's own
// BaseContext, if it had one, and layers Run's base context on top: values
// of the caller's context win, then base's, and the result is canceled when
// either is.
func composeBase(base context.Context, user func(net.Listener) context.Context) func(net.Listener) context.Context {
	if user == nil {
		return func(net.Listener) context.Context { return base }
	}
	return func(ln net.Listener) context.Context {
		uctx := user(ln)
		if uctx == nil {
			return base
		}
		ctx, cancel := context.WithCancelCause(uctx)
		stop := context.AfterFunc(base, func() { cancel(context.Cause(base)) })
		// Free the AfterFunc registration once the caller's context ends.
		context.AfterFunc(ctx, func() { stop() })
		return mergedContext{Context: ctx, fallback: base}
	}
}

// mergedContext looks values up in its embedded context first and in
// fallback second.
type mergedContext struct {
	context.Context                 //nolint:containedctx // a context wrapper must embed the context it wraps
	fallback        context.Context //nolint:containedctx // value-lookup fallback of the wrapper
}

// Value returns the value for key from the embedded context, or from the
// fallback when the embedded context has none.
func (c mergedContext) Value(key any) any {
	if v := c.Context.Value(key); v != nil {
		return v
	}
	return c.fallback.Value(key)
}

type drainKey struct{}

// Draining returns a channel that closes when the [Group] serving the
// request starts to shut down. Pass it a request's context. Handlers that
// stay open for long (server-sent events, long polls, watches) select on it
// to finish their response cleanly instead of being cut off when the
// shutdown timeout runs out.
//
// For a context that does not come from a server run by a Group, Draining
// returns nil, a channel that never closes.
func Draining(ctx context.Context) <-chan struct{} {
	if drain, ok := ctx.Value(drainKey{}).(context.Context); ok {
		return drain.Done()
	}
	return nil
}

// StreamContext returns a copy of ctx, normally a request's context, that is
// also canceled when the [Group] serving the request starts to shut down,
// with [ErrDraining] as its [context.Cause]. A long-lived handler passes it to
// whatever feeds its stream (a subscription, a query, a watch), which then
// ends without the handler selecting on [Draining]. The request's own
// context is unchanged.
//
// Call the returned function when the stream is over, usually with defer, to
// release the context's resources. A context derived from a request that
// arrives while the group is draining is already canceled. For a context
// that does not come from a server run by a Group, the result is canceled
// only with ctx or by the returned function. StreamContext is safe for
// concurrent use.
func StreamContext(ctx context.Context) (context.Context, context.CancelFunc) {
	stream, cancel := context.WithCancelCause(ctx)
	drain, ok := ctx.Value(drainKey{}).(context.Context)
	switch {
	case !ok:
		return stream, func() { cancel(nil) }
	case drain.Err() != nil:
		cancel(ErrDraining)
		return stream, func() {}
	}
	stop := context.AfterFunc(drain, func() { cancel(ErrDraining) })
	return stream, func() {
		stop()
		cancel(nil)
	}
}
