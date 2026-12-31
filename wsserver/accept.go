package wsserver

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/httpserver"
)

const (
	protocolHeader = "Sec-Websocket-Protocol"
	maxLoggedBytes = 200
)

// Upgrade describes one connection to accept.
type Upgrade struct {
	// Subject must come from the authenticated session and the route, never
	// from the ticket or the client.
	Subject Subject
	// Protocols are the application's subprotocols, best first, such as
	// "terminal.v1". At least one is required, because browsers fail a
	// connection whose offered protocols are all ignored.
	Protocols []string
	// Guard is required.
	Guard Guard
}

// Accept checks the request, uses up its ticket and upgrades it. On error it
// has already written the response: just return. The error has an
// *apperr.Error in its chain and wraps one of ErrInvalidOption,
// ErrInvalidSubject, ErrHandshake, ErrTokenRefused, ErrOrigin, ErrNoSession,
// ErrProtocol, ErrTicketRefused, ErrTooManyConns, ErrSessionEnded,
// ErrGuardFailed or ErrDraining. A ticket store error also wraps
// ErrTicketRefused. Only a refusal that comes from the ticket itself, or from
// the upgrade after it, uses the ticket up.
//
// Accept removes the ticket from r.Header before anything else, so later code
// cannot log it.
//
// A panic in code that Accept calls, such as the guard's first check, the
// ticket store or the error writer, is not recovered: the reserved place is
// freed, a connection that was already hijacked is closed and the panic
// continues.
//
// The handler must stay until the connection has ended: when it returns, the
// request's context ends and so does the connection.
func (s *Server) Accept(w http.ResponseWriter, r *http.Request, u Upgrade, opts ...ConnOption) (*Conn, error) {
	tickets, offered := takeTickets(r.Header)

	cfg, err := newConnConfig(s.cfg.connDefaults, opts)
	if err == nil {
		err = u.validate()
	}
	if err != nil {
		return nil, s.refuse(w, r, u, &refusal{apperr.CodeInternal, "invalid upgrade", err})
	}

	hj, f := s.checkRequest(w, r, u)
	if f != nil {
		var attrs []slog.Attr
		if errors.Is(f.err, ErrOrigin) {
			origin := r.Header.Get("Origin")
			attrs = append(attrs, slog.String("origin", origin[:min(len(origin), maxLoggedBytes)]))
		}
		return nil, s.refuse(w, r, u, f, attrs...)
	}
	switch {
	case len(tickets) == 0:
		f = &refusal{apperr.CodeForbidden, "no ticket", ErrTicketRefused}
	case len(tickets) > 1:
		f = &refusal{codeInvalidHandshake, "several tickets", ErrTicketRefused}
	case !slices.ContainsFunc(offered, u.speaks):
		f = &refusal{codeInvalidHandshake, "no common protocol", ErrProtocol}
	default:
		f = s.reserve(u.Subject.UserID)
	}
	if f != nil {
		return nil, s.refuse(w, r, u, f)
	}

	return s.admit(w, r, u, cfg, hj, tickets[0])
}

// Codes of refusals that apperr has no constant for.
const (
	codeInvalidHandshake apperr.Code = "invalid_handshake"
	// The codes apperr.CodeForStatus makes for 405 and 426.
	codeMethod  apperr.Code = "method_not_allowed"
	codeUpgrade apperr.Code = "upgrade_required"
)

// checkRequest runs the checks that have no side effect.
func (s *Server) checkRequest(w http.ResponseWriter, r *http.Request, u Upgrade) (http.Hijacker, *refusal) {
	if s.isShutting() || isClosed(httpserver.Draining(r.Context())) {
		return nil, drainingRefusal()
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		return nil, &refusal{codeMethod, "method not GET", ErrHandshake}
	}
	if r.ProtoMajor != 1 || r.ProtoMinor < 1 ||
		!hasToken(r.Header, "Connection", "upgrade") || !hasToken(r.Header, "Upgrade", "websocket") {
		w.Header().Set("Upgrade", "websocket")
		w.Header().Set("Connection", "Upgrade")
		return nil, &refusal{codeUpgrade, "not a websocket upgrade", ErrHandshake}
	}
	if !validVersionAndKey(r.Header) {
		w.Header().Set("Sec-WebSocket-Version", "13")
		return nil, &refusal{codeInvalidHandshake, "bad version or key", ErrHandshake}
	}
	hj, ok := findHijacker(w)
	if !ok {
		return nil, &refusal{apperr.CodeInternal, "response writer cannot be hijacked", ErrHandshake}
	}
	if hasBearer(r.Header) {
		return nil, &refusal{apperr.CodeForbidden, "bearer token", ErrTokenRefused}
	}
	// SameOrigin also accepts some requests without Origin; browsers always
	// send it for a WebSocket.
	if len(r.Header.Values("Origin")) != 1 || !session.SameOrigin(r, s.publicURL, s.cfg.loopbackAlias) {
		return nil, &refusal{apperr.CodeForbidden, "origin", ErrOrigin}
	}
	if u.Subject.UserID == "" || u.Subject.SessionID == "" {
		return nil, &refusal{apperr.CodeUnauthenticated, "no session", ErrNoSession}
	}
	if u.Subject.Resource == "" {
		return nil, &refusal{apperr.CodeInternal, "no resource", ErrInvalidSubject}
	}
	return hj, nil
}

// admit runs the steps that need the reserved place: the first check of the
// guard, the ticket and the upgrade. It frees the place unless the
// connection has started, also when something it calls panics.
func (s *Server) admit(w http.ResponseWriter, r *http.Request, u Upgrade, cfg connConfig,
	hj http.Hijacker, ticket string,
) (*Conn, error) {
	hw := &hijackWriter{ResponseWriter: w, hijacker: hj}
	started := false
	defer func() {
		if started {
			return
		}
		// After a panic past the hijack nobody else closes it. Closing fails
		// only for a connection that is already closed.
		if hw.conn != nil {
			_ = hw.conn.Close()
		}
		s.release(u.Subject.UserID, nil)
	}()

	if cause := s.firstCheck(r.Context(), u.Guard); cause != nil {
		f := &refusal{apperr.CodeUnauthenticated, "session ended", cause}
		switch {
		case errors.Is(cause, ErrDraining):
			f = drainingRefusal()
		case errors.Is(cause, ErrGuardFailed):
			f = &refusal{apperr.CodeUnavailable, "session check failed", cause}
		}
		return nil, s.refuse(w, r, u, f)
	}
	if err := s.tickets.Redeem(r.Context(), ticket, u.Subject); err != nil {
		f := &refusal{apperr.CodeForbidden, "ticket refused", ErrTicketRefused}
		if !errors.Is(err, ErrTicketRefused) {
			f = &refusal{apperr.CodeUnavailable, "ticket store", fmt.Errorf("%w: %w", ErrTicketRefused, err)}
		}
		return nil, s.refuse(w, r, u, f)
	}

	ws, err := websocket.Accept(hw, r, &websocket.AcceptOptions{
		Subprotocols: u.Protocols,
		// The origin was checked above, more strictly than the library does.
		InsecureSkipVerify: true,
		CompressionMode:    websocket.CompressionDisabled,
	})
	if err != nil {
		// The library has written its own response.
		f := &refusal{apperr.CodeInternal, "upgrade failed", ErrHandshake}
		s.logRefusal(r, u, f)
		return nil, apperr.Wrap(f.code, fmt.Errorf("%w: %w", f.err, err), "websocket refused: %s", f.reason)
	}
	ws.SetReadLimit(cfg.readLimit)
	c := s.start(r, u, cfg, ws, hw.conn)
	started = true
	return c, nil
}

// start creates the connection and its goroutines.
func (s *Server) start(r *http.Request, u Upgrade, cfg connConfig, ws *websocket.Conn, nc net.Conn) *Conn {
	// Read before anything exists that a panic of the clock would leave.
	started := s.cfg.clock.Now()
	c := &Conn{
		ws:       ws,
		raw:      prepareConn(nc, cfg.sendBuffer),
		cfg:      cfg,
		clock:    s.cfg.clock,
		logger:   s.cfg.logger,
		protocol: ws.Subprotocol(),
		queue:    newSendQueue(cfg.control, cfg.bulk),
		inbound:  make(chan outbound),
		done:     make(chan struct{}),
		closed:   make(chan struct{}),
	}
	c.log = []any{
		slog.String("pattern", r.Pattern),
		slog.String("user_id", u.Subject.UserID),
		slog.String("protocol", c.protocol),
	}
	// The connection's goroutines end through the connection, not through
	// the request's context, which only the supervisor watches.
	base := context.WithoutCancel(r.Context())
	sup := &supervisor{
		c:           c,
		drain:       httpserver.Draining(r.Context()),
		guard:       u.Guard,
		pingResult:  make(chan error, 1),
		checkResult: make(chan error, 1),
	}

	shutting := s.register(c)
	running := false
	defer func() {
		// Ending a draining connection calls the application's logger.
		if !running {
			s.unregister(c)
		}
	}()
	if shutting {
		c.end(ErrDraining)
	}
	readerDone, writerDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(readerDone)
		c.reader(base)
	}()
	go func() {
		defer close(writerDone)
		c.writer(base)
	}()
	reqCtx := r.Context()
	user, logger, attrs := u.Subject.UserID, s.cfg.logger, c.log
	go func() {
		defer s.release(user, c)
		sup.run(reqCtx, base, readerDone, writerDone)
		logger.Debug("websocket closed", append(slices.Clip(attrs),
			slog.String("reason", endReason(c.Err())),
			slog.Duration("duration", s.cfg.clock.Now().Sub(started)))...)
	}()
	running = true
	return c
}

// firstCheck returns nil when the sign-in is good, else ErrSessionEnded or
// ErrGuardFailed.
func (s *Server) firstCheck(ctx context.Context, g Guard) error {
	// A context that a drain canceled says nothing about the sign-in.
	draining := func() bool { return errors.Is(context.Cause(ctx), httpserver.ErrDraining) }
	if draining() {
		return ErrDraining
	}
	if cause := context.Cause(ctx); g.context && cause != nil {
		if g.signedOut(cause) {
			return ErrSessionEnded
		}
		return ErrGuardFailed
	}
	if g.Check == nil {
		return nil
	}
	checkCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		late    = s.cfg.clock.After(checkTimeout)
		checked = make(chan struct{})
		expired = make(chan bool, 1)
	)
	go func() {
		select {
		case <-late:
			cancel()
			expired <- true
		case <-checked:
			expired <- false
		}
	}()
	err := func() error {
		// Also on a panic, so that the timer's goroutine ends.
		defer close(checked)
		return g.Check(checkCtx)
	}()
	timedOut := <-expired
	switch cause := classify(err); {
	case draining():
		return ErrDraining
	case timedOut:
		return ErrGuardFailed
	default:
		return cause
	}
}

func (u Upgrade) validate() error {
	if !u.Guard.valid() {
		return fmt.Errorf("%w: the guard needs a check, or is an unchanged ContextGuard; "+
			"the interval must not be negative", ErrInvalidOption)
	}
	if len(u.Protocols) == 0 {
		return fmt.Errorf("%w: no protocols", ErrInvalidOption)
	}
	for _, p := range u.Protocols {
		if !isToken(p) || isTicket(p) {
			return fmt.Errorf("%w: a protocol must be a token that does not start with %q", ErrInvalidOption, ticketPrefix)
		}
	}
	return nil
}

func (u Upgrade) speaks(offered string) bool {
	return slices.ContainsFunc(u.Protocols, func(p string) bool { return strings.EqualFold(p, offered) })
}

func isToken(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte("()<>@,;:\\\"/[]?={}", c) >= 0 {
			return false
		}
	}
	return s != ""
}

func isTicket(protocol string) bool {
	return len(protocol) >= len(ticketPrefix) && strings.EqualFold(protocol[:len(ticketPrefix)], ticketPrefix)
}

// takeTickets removes every offered ticket from h and returns them and the
// other offered protocols.
func takeTickets(h http.Header) (tickets, others []string) {
	for key, values := range h {
		if !strings.EqualFold(key, protocolHeader) {
			continue
		}
		delete(h, key)
		for _, v := range values {
			for p := range strings.SplitSeq(v, ",") {
				switch p = strings.TrimSpace(p); {
				case p == "":
				case isTicket(p):
					tickets = append(tickets, p)
				default:
					others = append(others, p)
				}
			}
		}
	}
	if len(others) > 0 {
		h.Set(protocolHeader, strings.Join(others, ", "))
	}
	return tickets, others
}

func hasToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for t := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

func hasBearer(h http.Header) bool {
	for _, v := range h.Values("Authorization") {
		for part := range strings.SplitSeq(v, ",") {
			scheme, _, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(part, "\t", " ")), " ")
			if strings.EqualFold(scheme, "Bearer") {
				return true
			}
		}
	}
	return false
}

func validVersionAndKey(h http.Header) bool {
	version, keys := h.Values("Sec-WebSocket-Version"), h.Values("Sec-WebSocket-Key")
	if len(version) != 1 || version[0] != "13" || len(keys) != 1 {
		return false
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keys[0]))
	return err == nil && len(key) == 16
}

// findHijacker follows Unwrap as http.ResponseController does.
func findHijacker(w http.ResponseWriter) (http.Hijacker, bool) {
	for {
		switch t := w.(type) {
		case http.Hijacker:
			return t, true
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return nil, false
		}
	}
}

// hijackWriter keeps the connection the library hijacks, to bound its end.
type hijackWriter struct {
	http.ResponseWriter

	hijacker http.Hijacker
	conn     net.Conn
}

// Hijack hijacks the underlying connection.
func (h *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := h.hijacker.Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("wsserver: hijack: %w", err)
	}
	h.conn = conn
	return conn, rw, nil
}

// prepareConn sets the send buffer and returns the connection under any
// wrapper, such as TLS.
func prepareConn(c net.Conn, sendBuffer int) net.Conn {
	for {
		if b, ok := c.(interface{ SetWriteBuffer(bytes int) error }); ok && sendBuffer > 0 {
			// A socket that refuses keeps its default.
			_ = b.SetWriteBuffer(sendBuffer)
		}
		w, ok := c.(interface{ NetConn() net.Conn })
		if !ok {
			return c
		}
		c = w.NetConn()
	}
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func endReason(cause error) string {
	var closeErr *CloseError
	switch {
	case errors.As(cause, &closeErr):
		return "peer closed"
	case errors.Is(cause, ErrSessionEnded):
		return "session ended"
	case errors.Is(cause, ErrGuardFailed):
		return "session check failed"
	case errors.Is(cause, ErrDraining):
		return "draining"
	case errors.Is(cause, ErrPingTimeout):
		return "ping timeout"
	case errors.Is(cause, ErrWriteTimeout):
		return "write timeout"
	case errors.Is(cause, ErrMessageTooBig):
		return "message too big"
	default:
		return "closed"
	}
}
