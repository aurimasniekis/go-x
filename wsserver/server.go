package wsserver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/clock"
)

// Server accepts WebSockets for one public origin and tracks the open ones.
// Create it with New; the zero value is not usable. Safe for concurrent use.
type Server struct {
	publicURL string
	tickets   *Tickets
	cfg       serverConfig

	mu sync.Mutex
	// total counts the reserved places, users the same per user.
	total    int
	users    map[string]int
	conns    map[*Conn]struct{}
	shutting bool
	// idle is closed when a shutting down server has no connection left.
	idle chan struct{}
}

// New returns a Server for the application served at publicURL, such as
// "https://app.example.com" (scheme, host and port, no path). It returns an
// error wrapping ErrInvalidOption for another form, nil tickets or a bad
// option.
func New(publicURL string, tickets *Tickets, opts ...ServerOption) (*Server, error) {
	cfg := serverConfig{
		logger:     slog.New(slog.DiscardHandler),
		clock:      clock.System(),
		maxConns:   defaultMaxConns,
		maxPerUser: defaultMaxConnsPerUser,
	}
	for _, o := range opts {
		if o == nil {
			return nil, fmt.Errorf("%w: nil option", ErrInvalidOption)
		}
		if err := o(&cfg); err != nil {
			return nil, err
		}
	}
	if _, err := newConnConfig(cfg.connDefaults); err != nil {
		return nil, err
	}
	// A configured URL is a public origin when a request from exactly that
	// origin would pass the check, so the two cannot disagree.
	probe := &http.Request{Header: http.Header{"Origin": {publicURL}}}
	if !session.SameOrigin(probe, publicURL, false) {
		return nil, fmt.Errorf("%w: public URL is not an http or https origin", ErrInvalidOption)
	}
	if tickets == nil || tickets.store == nil {
		return nil, fmt.Errorf("%w: no tickets", ErrInvalidOption)
	}
	return &Server{
		publicURL: publicURL,
		tickets:   tickets,
		cfg:       cfg,
		users:     map[string]int{},
		conns:     map[*Conn]struct{}{},
	}, nil
}

// reserve takes a place for a connection of the user. The error is the
// refusal.
func (s *Server) reserve(user string) *refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.shutting:
		return drainingRefusal()
	case s.cfg.maxConns > 0 && s.total >= s.cfg.maxConns:
		return &refusal{apperr.CodeUnavailable, "server full", ErrTooManyConns}
	case s.cfg.maxPerUser > 0 && s.users[user] >= s.cfg.maxPerUser:
		return &refusal{apperr.CodeRateLimited, "user connection limit", ErrTooManyConns}
	}
	s.total++
	s.users[user]++
	return nil
}

func (s *Server) release(user string, c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, c)
	s.total--
	if s.users[user]--; s.users[user] == 0 {
		delete(s.users, user)
	}
	s.signalIdleLocked()
}

// signalIdleLocked closes idle once. s.mu must be held.
func (s *Server) signalIdleLocked() {
	if s.total != 0 || s.idle == nil {
		return
	}
	select {
	case <-s.idle:
	default:
		close(s.idle)
	}
}

// register adds an accepted connection and reports whether the server is
// shutting down.
func (s *Server) register(c *Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns[c] = struct{}{}
	return s.shutting
}

// unregister forgets a connection that did not start. Its place stays taken
// until release.
func (s *Server) unregister(c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, c)
}

func (s *Server) open() []*Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		out = append(out, c)
	}
	return out
}

func (s *Server) isShutting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shutting
}

// Shutdown refuses new connections, ends the open ones with ErrDraining and
// waits until they are closed. When ctx ends first it cuts the rest and
// returns ctx's error wrapped. Call it after httpserver.Group.Run returns:
// net/http does not wait for WebSockets. Calling it again waits again.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.shutting = true
	if s.idle == nil {
		s.idle = make(chan struct{})
	}
	idle := s.idle
	s.signalIdleLocked()
	s.mu.Unlock()

	for _, c := range s.open() {
		c.end(ErrDraining)
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
	}
	// Both may be ready; an idle server has nothing to cut.
	select {
	case <-idle:
		return nil
	default:
	}
	for _, c := range s.open() {
		// Closing fails only for a connection that is already closed.
		_ = c.raw.Close()
	}
	return fmt.Errorf("wsserver: shutdown: %w", ctx.Err())
}

func drainingRefusal() *refusal {
	return &refusal{apperr.CodeUnavailable, "draining", ErrDraining}
}

// refusal is why Accept turns a request away. reason is fixed words, safe to
// log and to show.
type refusal struct {
	code   apperr.Code
	reason string
	err    error
}

// refuse writes the refusal, logs it and returns its error.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, u Upgrade, f *refusal, attrs ...slog.Attr) error {
	err := apperr.Wrap(f.code, f.err, "websocket refused: %s", f.reason)
	s.logRefusal(r, u, f, attrs...)
	if s.cfg.errorWriter != nil {
		s.cfg.errorWriter(w, r, err)
	} else {
		// A failed write means the client is gone.
		_ = apperr.WriteProblem(w, r, err)
	}
	return err
}

func (s *Server) logRefusal(r *http.Request, u Upgrade, f *refusal, attrs ...slog.Attr) {
	status := apperr.HTTPStatus(f.code)
	level := slog.LevelInfo
	if status >= http.StatusInternalServerError {
		level = slog.LevelWarn
	}
	all := append([]slog.Attr{
		slog.String("reason", f.reason),
		slog.Int("status", status),
		slog.String("pattern", r.Pattern),
		slog.String("user_id", u.Subject.UserID),
	}, attrs...)
	s.cfg.logger.LogAttrs(r.Context(), level, "websocket refused", all...)
}
