package wsserver_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/wsserver"
)

// recorder is a response writer that claims to be hijackable.
type recorder struct{ *httptest.ResponseRecorder }

var errNoHijack = errors.New("no hijack")

func (recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, errNoHijack }

// unwrapper hides the hijacker behind Unwrap, like a middleware's writer.
type unwrapper struct{ http.ResponseWriter }

func (u unwrapper) Unwrap() http.ResponseWriter { return u.ResponseWriter }

func upgradeRequest(t *testing.T, ticket string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/socket/42", nil)
	r.Header.Set("Connection", "keep-alive, Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(make([]byte, 16)))
	r.Header.Set("Origin", origin)
	r.Header.Set("Sec-WebSocket-Protocol", protocol+", "+ticket)
	return r
}

func newServer(t *testing.T, tickets *wsserver.Tickets, opts ...wsserver.ServerOption) *wsserver.Server {
	t.Helper()
	s, err := wsserver.New(origin, tickets, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func goodUpgrade() wsserver.Upgrade {
	return wsserver.Upgrade{Subject: subject(), Protocols: []string{protocol}, Guard: goodGuard()}
}

func failing(err error) wsserver.Guard {
	return wsserver.Guard{Check: func(context.Context) error { return err }}
}

// refusalCase is one request that Accept turns away.
type refusalCase struct {
	name   string
	change func(r *http.Request, u *wsserver.Upgrade)
	writer func(w recorder) http.ResponseWriter
	opts   []wsserver.ConnOption
	status int
	code   apperr.Code
	err    error
	header [2]string
}

func refusalCases() []refusalCase {
	set := func(key string, values ...string) func(*http.Request, *wsserver.Upgrade) {
		return func(r *http.Request, _ *wsserver.Upgrade) {
			r.Header.Del(key)
			for _, v := range values {
				r.Header.Add(key, v)
			}
		}
	}
	upgrade := func(f func(u *wsserver.Upgrade)) func(*http.Request, *wsserver.Upgrade) {
		return func(_ *http.Request, u *wsserver.Upgrade) { f(u) }
	}
	invalid := func(name string, f func(u *wsserver.Upgrade)) refusalCase {
		return refusalCase{name: name, change: upgrade(f), status: 500, code: apperr.CodeInternal, err: wsserver.ErrInvalidOption}
	}
	handshake := func(name string, change func(*http.Request, *wsserver.Upgrade), status int, code apperr.Code) refusalCase {
		return refusalCase{name: name, change: change, status: status, code: code, err: wsserver.ErrHandshake}
	}
	origins := func(name string, values ...string) refusalCase {
		return refusalCase{name: name, change: set("Origin", values...), status: 403, code: apperr.CodeForbidden, err: wsserver.ErrOrigin}
	}
	bearer := func(name string, values ...string) refusalCase {
		return refusalCase{
			name: name, change: set("Authorization", values...),
			status: 403, code: apperr.CodeForbidden, err: wsserver.ErrTokenRefused,
		}
	}
	noUpgrade := handshake("no upgrade", set("Upgrade"), 426, "upgrade_required")
	noUpgrade.header = [2]string{"Upgrade", "websocket"}
	method := handshake("method", func(r *http.Request, _ *wsserver.Upgrade) { r.Method = http.MethodPost }, 405, "method_not_allowed")
	method.header = [2]string{"Allow", "GET"}
	hijack := handshake("no hijacker", nil, 500, apperr.CodeInternal)
	hijack.writer = func(w recorder) http.ResponseWriter { return unwrapper{w.ResponseRecorder} }

	cases := []refusalCase{
		invalid("zero guard", func(u *wsserver.Upgrade) { u.Guard = wsserver.Guard{} }),
		invalid("negative interval", func(u *wsserver.Upgrade) { u.Guard.Every = -1 }),
		invalid("no protocols", func(u *wsserver.Upgrade) { u.Protocols = nil }),
		invalid("ticket protocol", func(u *wsserver.Upgrade) { u.Protocols = []string{"Ticket.v1"} }),
		invalid("protocol with a space", func(u *wsserver.Upgrade) { u.Protocols = []string{"a b"} }),
		{name: "bad option", opts: []wsserver.ConnOption{wsserver.WithReadLimit(0)}, status: 500, code: apperr.CodeInternal, err: wsserver.ErrInvalidOption},
		method,
		noUpgrade,
		handshake("no connection header", set("Connection", "keep-alive"), 426, "upgrade_required"),
		handshake("HTTP/2", func(r *http.Request, _ *wsserver.Upgrade) { r.ProtoMajor, r.ProtoMinor = 2, 0 }, 426, "upgrade_required"),
		handshake("HTTP/1.0", func(r *http.Request, _ *wsserver.Upgrade) { r.ProtoMinor = 0 }, 426, "upgrade_required"),
		handshake("version", set("Sec-WebSocket-Version", "8"), 400, "invalid_handshake"),
		handshake("no key", set("Sec-WebSocket-Key"), 400, "invalid_handshake"),
		handshake("short key", set("Sec-WebSocket-Key", "c2hvcnQ="), 400, "invalid_handshake"),
		handshake("two keys", set("Sec-WebSocket-Key", "AAAAAAAAAAAAAAAAAAAAAA==", "AAAAAAAAAAAAAAAAAAAAAA=="), 400, "invalid_handshake"),
		hijack,
		bearer("bearer", "Bearer abc"),
		bearer("bearer in a second header", "Basic abc", "bEARER abc"),
		bearer("bearer in a list", "Basic abc, Bearer\tabc"),
		origins("no origin"),
		origins("two origins", origin, origin),
		origins("null origin", "null"),
		origins("other scheme", "http://app.example.com"),
		origins("other port", "https://app.example.com:8443"),
		origins("subdomain", "https://evil.app.example.com"),
		origins("loopback", "http://127.0.0.1"),
		{
			name: "no origin but same site", change: func(r *http.Request, _ *wsserver.Upgrade) {
				r.Header.Del("Origin")
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			}, status: 403, code: apperr.CodeForbidden, err: wsserver.ErrOrigin,
		},
		{name: "no user", change: upgrade(func(u *wsserver.Upgrade) { u.Subject.UserID = "" }), status: 401, code: apperr.CodeUnauthenticated, err: wsserver.ErrNoSession},
		{name: "no session", change: upgrade(func(u *wsserver.Upgrade) { u.Subject.SessionID = "" }), status: 401, code: apperr.CodeUnauthenticated, err: wsserver.ErrNoSession},
		{name: "no resource", change: upgrade(func(u *wsserver.Upgrade) { u.Subject.Resource = "" }), status: 500, code: apperr.CodeInternal, err: wsserver.ErrInvalidSubject},
		{name: "unknown protocol", change: upgrade(func(u *wsserver.Upgrade) { u.Protocols = []string{"other.v1"} }), status: 400, code: "invalid_handshake", err: wsserver.ErrProtocol},
		{name: "session ended", change: upgrade(func(u *wsserver.Upgrade) { u.Guard = failing(wsserver.ErrSessionEnded) }), status: 401, code: apperr.CodeUnauthenticated, err: wsserver.ErrSessionEnded},
		{name: "unauthorized", change: upgrade(func(u *wsserver.Upgrade) { u.Guard = failing(session.ErrUnauthorized) }), status: 401, code: apperr.CodeUnauthenticated, err: wsserver.ErrSessionEnded},
		{name: "check failed", change: upgrade(func(u *wsserver.Upgrade) { u.Guard = failing(errors.New("database down")) }), status: 503, code: apperr.CodeUnavailable, err: wsserver.ErrGuardFailed},
	}
	return cases
}

func accept(t *testing.T, s *wsserver.Server, c refusalCase, r *http.Request) (*httptest.ResponseRecorder, error) {
	t.Helper()
	u := goodUpgrade()
	if c.change != nil {
		c.change(r, &u)
	}
	rec := recorder{httptest.NewRecorder()}
	var w http.ResponseWriter = rec
	if c.writer != nil {
		w = c.writer(rec)
	}
	conn, err := s.Accept(w, r, u, c.opts...)
	if conn != nil {
		t.Fatal("accepted")
	}
	return rec.ResponseRecorder, err
}

func wantRefusal(t *testing.T, rec *httptest.ResponseRecorder, err error, c refusalCase) {
	t.Helper()
	if !errors.Is(err, c.err) {
		t.Errorf("error = %v, want %v", err, c.err)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Code != c.code {
		t.Errorf("error = %v, want code %s", err, c.code)
	}
	var body struct{ Code apperr.Code }
	if jsonErr := json.Unmarshal(rec.Body.Bytes(), &body); jsonErr != nil {
		t.Fatal(jsonErr)
	}
	if rec.Code != c.status || body.Code != c.code {
		t.Errorf("response %d %s, want %d %s", rec.Code, body.Code, c.status, c.code)
	}
	if c.header[0] != "" && rec.Header().Get(c.header[0]) != c.header[1] {
		t.Errorf("%s = %q", c.header[0], rec.Header().Get(c.header[0]))
	}
}

// Every refusal before the ticket is redeemed leaves the ticket usable, keeps
// it out of the response and takes it out of the request.
func TestAcceptRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range refusalCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tickets := newTickets(t)
			s := newServer(t, tickets, wsserver.WithMaxConns(1))
			ticket := issue(t, tickets, subject())
			r := upgradeRequest(t, ticket)
			rec, err := accept(t, s, c, r)
			wantRefusal(t, rec, err, c)
			for _, secret := range []string{ticket, strings.TrimPrefix(ticket, "ticket.")} {
				for where, text := range map[string]string{
					"header": headerText(rec.Header()), "body": rec.Body.String(),
					"error": err.Error(), "request": headerText(r.Header),
				} {
					if strings.Contains(text, secret) {
						t.Errorf("the ticket is in the %s", where)
					}
				}
			}
			if err := tickets.Redeem(t.Context(), ticket, subject()); err != nil {
				t.Errorf("the ticket is used up: %v", err)
			}
		})
	}
}

func headerText(h http.Header) string {
	var b strings.Builder
	_ = h.Write(&b)
	return b.String()
}

func TestAcceptTicketRefusals(t *testing.T) {
	t.Parallel()
	ticketCase := func(status int, code apperr.Code) refusalCase {
		return refusalCase{status: status, code: code, err: wsserver.ErrTicketRefused}
	}
	store := &recordingStore{TicketStore: wsserver.NewMemoryTicketStore(nil)}
	tickets := newTickets(t, wsserver.WithTicketStore(store))
	s := newServer(t, tickets, wsserver.WithMaxConns(1))
	try := func(c refusalCase, ticket string) {
		t.Helper()
		rec, err := accept(t, s, c, upgradeRequest(t, ticket))
		wantRefusal(t, rec, err, c)
	}
	first, second := issue(t, tickets, subject()), issue(t, tickets, subject())

	try(ticketCase(403, apperr.CodeForbidden), "chat.v1") // no ticket
	two := ticketCase(400, "invalid_handshake")
	two.change = func(r *http.Request, _ *wsserver.Upgrade) {
		r.Header.Add("Sec-WebSocket-Protocol", second)
	}
	try(two, first)
	try(ticketCase(403, apperr.CodeForbidden), "ticket.unknown")
	other := subject()
	other.Resource = "terminal:43"
	try(ticketCase(403, apperr.CodeForbidden), issue(t, tickets, other))

	broken := errors.New("store down")
	store.fail = broken
	down := ticketCase(503, apperr.CodeUnavailable)
	rec, err := accept(t, s, down, upgradeRequest(t, first))
	wantRefusal(t, rec, err, down)
	if !errors.Is(err, broken) {
		t.Errorf("error = %v", err)
	}
	store.fail = nil

	// The upgrade itself fails: the ticket is used up, the place is free.
	_, err = accept(t, s, refusalCase{}, upgradeRequest(t, first))
	if !errors.Is(err, wsserver.ErrHandshake) || !errors.Is(err, errNoHijack) {
		t.Errorf("error = %v", err)
	}
	try(ticketCase(403, apperr.CodeForbidden), first)
}

// With several faults the earliest check answers.
func TestAcceptOrder(t *testing.T) {
	t.Parallel()
	cases := refusalCases()
	byName := map[string]refusalCase{}
	for _, c := range cases {
		byName[c.name] = c
	}
	order := []string{"zero guard", "method", "no upgrade", "version", "bearer", "no origin", "no session", "unknown protocol", "check failed"}
	for i := range len(order) - 1 {
		t.Run(order[i], func(t *testing.T) {
			t.Parallel()
			tickets := newTickets(t)
			s := newServer(t, tickets)
			want := byName[order[i]]
			both := want
			both.change = func(r *http.Request, u *wsserver.Upgrade) {
				for _, name := range order[i:] {
					if name == order[i] {
						continue
					}
					byName[name].change(r, u)
				}
				want.change(r, u)
			}
			rec, err := accept(t, s, both, upgradeRequest(t, issue(t, tickets, subject())))
			wantRefusal(t, rec, err, both)
		})
	}
}

// The limits count places from before the first check of the guard.
func TestConnectionLimits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opt    wsserver.ServerOption
		user   string
		status int
		code   apperr.Code
	}{
		"server": {wsserver.WithMaxConns(1), "bob", 503, apperr.CodeUnavailable},
		"user":   {wsserver.WithMaxConnsPerUser(1), "alice", 429, apperr.CodeRateLimited},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tickets := newTickets(t)
			s := newServer(t, tickets, tc.opt)
			checking, release := make(chan struct{}), make(chan struct{})
			holder := refusalCase{change: func(_ *http.Request, u *wsserver.Upgrade) {
				u.Guard = wsserver.Guard{Check: func(context.Context) error {
					close(checking)
					<-release
					return wsserver.ErrSessionEnded
				}}
			}}
			held := make(chan error, 1)
			request := upgradeRequest(t, issue(t, tickets, subject()))
			go func() {
				_, err := accept(t, s, holder, request)
				held <- err
			}()
			<-checking

			other := subject()
			other.UserID = tc.user
			ticket := issue(t, tickets, other)
			full := refusalCase{
				change: func(_ *http.Request, u *wsserver.Upgrade) { u.Subject = other },
				status: tc.status, code: tc.code, err: wsserver.ErrTooManyConns,
			}
			rec, err := accept(t, s, full, upgradeRequest(t, ticket))
			wantRefusal(t, rec, err, full)
			close(release)
			if err := <-held; !errors.Is(err, wsserver.ErrSessionEnded) {
				t.Errorf("the held accept: %v", err)
			}
			// The place is free again, and the ticket still good.
			_, err = accept(t, s, refusalCase{change: full.change}, upgradeRequest(t, ticket))
			if !errors.Is(err, errNoHijack) {
				t.Errorf("after the release: %v", err)
			}
		})
	}
}

// Accepted origins and Authorization schemes reach the upgrade, also through
// a wrapped response writer.
func TestAcceptAllows(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		header, value string
		opts          []wsserver.ServerOption
		public        string
	}{
		"letter case":  {header: "Origin", value: "HTTPS://App.Example.Com"},
		"default port": {header: "Origin", value: "https://app.example.com:443"},
		"basic auth":   {header: "Authorization", value: "Basic dXNlcjpwYXNz"},
		"loopback alias": {
			header: "Origin", value: "http://127.0.0.1:8080", public: "http://localhost:8080",
			opts: []wsserver.ServerOption{wsserver.WithLoopbackAlias()},
		},
		"unlimited": {header: "Origin", value: origin, opts: []wsserver.ServerOption{
			wsserver.WithMaxConns(0), wsserver.WithMaxConnsPerUser(0),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tickets := newTickets(t)
			if tc.public == "" {
				tc.public = origin
			}
			s, err := wsserver.New(tc.public, tickets, tc.opts...)
			if err != nil {
				t.Fatal(err)
			}
			r := upgradeRequest(t, issue(t, tickets, subject()))
			r.Header.Set(tc.header, tc.value)
			_, err = s.Accept(unwrapper{recorder{httptest.NewRecorder()}}, r, goodUpgrade())
			if !errors.Is(err, errNoHijack) {
				t.Errorf("Accept = %v", err)
			}
		})
	}
}

// The ticket is found in any header line and leaves the other protocols.
func TestAcceptStripsTheTicket(t *testing.T) {
	t.Parallel()
	tickets := newTickets(t)
	s := newServer(t, tickets)
	ticket := issue(t, tickets, subject())
	r := upgradeRequest(t, "chat.v1")
	r.Header.Add("Sec-WebSocket-Protocol", " "+ticket+" ,")
	_, err := accept(t, s, refusalCase{}, r)
	if !errors.Is(err, errNoHijack) {
		t.Fatalf("Accept = %v", err)
	}
	if got := r.Header.Values("Sec-WebSocket-Protocol"); len(got) != 1 || got[0] != protocol+", chat.v1" {
		t.Errorf("protocols left = %q", got)
	}
}

func TestErrorWriter(t *testing.T) {
	t.Parallel()
	var got error
	s := newServer(t, newTickets(t), wsserver.WithErrorWriter(func(w http.ResponseWriter, _ *http.Request, err error) {
		got = err
		w.WriteHeader(http.StatusTeapot)
	}))
	rec := httptest.NewRecorder()
	_, err := s.Accept(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/socket/42", nil), goodUpgrade())
	if rec.Code != http.StatusTeapot || !errors.Is(got, wsserver.ErrHandshake) || got.Error() != err.Error() {
		t.Errorf("%d, %v, %v", rec.Code, got, err)
	}
}

func TestNewInvalid(t *testing.T) {
	t.Parallel()
	tickets := newTickets(t)
	for _, url := range []string{"", "app.example.com", "https://app.example.com/", "https://app.example.com/app", "ws://app.example.com", "https://a@b.example.com"} {
		if _, err := wsserver.New(url, tickets); !errors.Is(err, wsserver.ErrInvalidOption) {
			t.Errorf("New(%q) = %v", url, err)
		}
	}
	for name, tk := range map[string]*wsserver.Tickets{"nil": nil, "zero": {}} {
		if _, err := wsserver.New(origin, tk); !errors.Is(err, wsserver.ErrInvalidOption) {
			t.Errorf("%s tickets: %v", name, err)
		}
	}
	for name, o := range map[string]wsserver.ServerOption{
		"nil":           nil,
		"logger":        wsserver.WithLogger(nil),
		"clock":         wsserver.WithClock(nil),
		"max":           wsserver.WithMaxConns(-1),
		"per user":      wsserver.WithMaxConnsPerUser(-1),
		"error writer":  wsserver.WithErrorWriter(nil),
		"conn default":  wsserver.WithConnDefaults(wsserver.WithReadLimit(-1)),
		"nil default":   wsserver.WithConnDefaults(nil),
		"ping":          wsserver.WithConnDefaults(wsserver.WithPing(0, 1)),
		"pong":          wsserver.WithConnDefaults(wsserver.WithPing(1, 0)),
		"write timeout": wsserver.WithConnDefaults(wsserver.WithWriteTimeout(0)),
		"close timeout": wsserver.WithConnDefaults(wsserver.WithCloseTimeout(0)),
		"control queue": wsserver.WithConnDefaults(wsserver.WithControlQueue(0, 1)),
		"bulk queue":    wsserver.WithConnDefaults(wsserver.WithBulkQueue(1, 0)),
		"send buffer":   wsserver.WithConnDefaults(wsserver.WithSendBuffer(-1)),
		"close status":  wsserver.WithConnDefaults(wsserver.WithCloseStatus(nil)),
	} {
		if _, err := wsserver.New(origin, tickets, o); !errors.Is(err, wsserver.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
